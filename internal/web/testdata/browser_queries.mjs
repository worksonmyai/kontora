// Counts use the full query. Rows are limited to the requested page.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { posix } from 'node:path';
import { cardStateKey } from '../ui/card_state.js';

const progressStatuses = ['in_progress', 'paused', 'todo'];
const builtinStatuses = ['open', ...progressStatuses, 'human_review', 'done', 'cancelled'];
const facetKeys = ['project', 'agent', 'epic', 'machine'];
const flags = ['needs-input', 'unmerged', 'retry', 'scheduled'];
const folderOf = t => t.source || 'primary';
const primary = t => folderOf(t) === 'primary';
const executionSource = t => primary(t) || folderOf(t).startsWith('server-');
const compareIdentity = (a, b) => order(folderOf(a), folderOf(b)) || order(a.id, b.id);
const passive = t => primary(t) && t.kind === 'epic' && t.epic_execution !== 'agent';
const active = t => !passive(t) && (t.execution_active ?? t.status === 'in_progress');
const waiting = t => executionSource(t) && t.kontora && t.waiting_for_input && active(t) && !passive(t);
const sectionRank = { waiting: -1, running: 0, queued: 1, paused: 2, idle: 3, unmerged: 0, done: 1, merged: 2 };
const millis = value => Date.parse(value) || 0;
const order = (a, b) => a < b ? -1 : a > b ? 1 : 0;
const rankProgress = t => progressStatuses.includes(t.status) ? progressStatuses.indexOf(t.status) : 99;
const reviewTime = t => t.finished_at || t.updated_at || t.created_at;
const inc = (map, key) => { map[key] = (map[key] || 0) + 1; };
const counter = () => Object.create(null);
const lower = value => (value || '').toLowerCase();
const ranged = (value, { from_ms, to_ms }) => value >= (from_ms ?? -Infinity) && value <= (to_ms ?? Infinity);
const includesText = (values, text) => !text || values.some(value => lower(value).includes(lower(text)));
export const isArchived = t => !!t.archived_at || t.status === 'archived' || t.status === 'closed';

function checkFields(value, fields) {
  assert.ok(value && typeof value === 'object' && !Array.isArray(value));
  for (const key of Object.keys(value)) assert.ok(fields.includes(key), `Unexpected field ${key}: ${JSON.stringify(value)}`);
}

function checkActivityRange(range) {
  checkFields(range, ['from_ms', 'to_ms']);
  const { from_ms, to_ms } = range;
  assert.ok((from_ms != null || to_ms != null) && (from_ms == null || Number.isInteger(from_ms)) &&
    (to_ms == null || Number.isInteger(to_ms)) && (from_ms ?? -Infinity) <= (to_ms ?? Infinity));
}

function listSort(rows, column, states) {
  const time = t => millis(column === 'human_review' ? reviewTime(t) : (active(t) && t.started_at) || t.created_at);
  const waitTime = t => t.waiting_since ? Date.parse(t.waiting_since) : Infinity;
  const sectionOrder = (a, b) => {
    if (!states || (column !== 'in_progress' && column !== 'done')) return 0;
    const left = states.get(a), right = states.get(b);
    if (left !== right) return sectionRank[left] - sectionRank[right];
    if (left === 'waiting') return order(waitTime(a), waitTime(b)) || rankProgress(a) - rankProgress(b);
    return 0;
  };
  return rows.sort((a, b) => sectionOrder(a, b) ||
    (!states && column === 'in_progress' ? rankProgress(a) - rankProgress(b) : 0) || time(b) - time(a) ||
    order(a.title, b.title) || order(a.id, b.id) || order(folderOf(a), folderOf(b)));
}

function flagMatch(ticket, flag) {
  const inToday = value => String(value || '').startsWith('2026-12-09T');
  switch (flag) {
    case 'needs-input': return waiting(ticket);
    case 'unmerged': return ticket.status === 'done' && ticket.merge_state === 'unmerged';
    case 'retry': return ticket.attempt > 0;
    case 'scheduled': return ticket.status === 'open' && !!ticket.scheduled_at;
    case 'shipped-today': return primary(ticket) && ticket.status === 'done' && inToday(ticket.finished_at);
    case 'waiting': return primary(ticket) && (waiting(ticket) || ticket.status === 'human_review' || ticket.workflow_wait?.outcome === 'blocked');
    case 'scheduled-today': return primary(ticket) && ticket.status === 'open' && inToday(ticket.scheduled_at) && ticket.scheduled_at > '2026-12-09T16:08:00Z';
    case 'failed-today': return primary(ticket) && (ticket.history || []).some(run => inToday(run.completed_at) && (run.exit_code > 0 || ['failed', 'protocol_error'].includes(run.run_outcome)));
    case 'running': return executionSource(ticket) && (primary(ticket) || ticket.kontora) && active(ticket);
    default: assert.fail(`Unknown fixture query flag: ${flag}`);
  }
}

function matchesTerms(terms, value, exactCase = false) {
  return !terms?.length || terms.some(term => term.exact
    ? (exactCase ? value === term.value : lower(value) === lower(term.value))
    : lower(value).includes(lower(term.value)));
}

function lastActivity(ticket) {
  return Math.max(...['created_at', 'updated_at', 'started_at', 'finished_at'].map(key => Date.parse(ticket[key])).filter(Number.isFinite));
}

function matches(ticket, query, facetValue, omit = '', extra = []) {
  if (!includesText([ticket.id, ticket.title, posix.basename(ticket.path || ''), ticket.pipeline, ...extra], query.text)) return false;
  if (!facetKeys.every(key => key === omit || (key === 'machine' && ticket.status === 'open') ||
      matchesTerms(query[key], facetValue(ticket, key), key === 'project'))) return false;
  if (omit !== 'is' && query.flags?.length && !query.flags.some(flag => flagMatch(ticket, flag))) return false;
  if (omit !== 'active' && query.activity?.length) {
    const date = lastActivity(ticket);
    if (!Number.isFinite(date) || !query.activity.some(bounds => ranged(date, bounds))) return false;
  }
  return true;
}

function stableJSON(value) {
  if (!value || typeof value !== 'object') return JSON.stringify(value);
  if (Array.isArray(value)) return '[' + value.map(stableJSON).join(',') + ']';
  return '{' + Object.keys(value).sort().map(key => JSON.stringify(key) + ':' + stableJSON(value[key])).join(',') + '}';
}

function pageKey(query, column, group) {
  const { windows, retry, excluded, activity_facets, ...scope } = query;
  return createHash('sha256').update(stableJSON([scope, column, group || ''])).digest().subarray(0, 16);
}

function pageOffset(cursor, key) {
  if (!cursor) return 0;
  const token = Buffer.from(cursor, 'base64url');
  assert.ok(token.length === 36 && token.subarray(0, 16).equals(key), 'Continuation must match the query and window');
  return token.readUInt32BE(16);
}

function continuation(key, offset, snapshot) {
  const token = Buffer.alloc(36);
  key.copy(token);
  token.writeUInt32BE(offset, 16);
  snapshot.copy(token, 20, 0, 16);
  return token.toString('base64url');
}

const DAY = 86400000;
function dayGrouper(day, zone, column) {
  const formatter = new Intl.DateTimeFormat('en-CA', { timeZone: zone, year: 'numeric', month: '2-digit', day: '2-digit' });
  const ymd = time => {
    const p = Object.fromEntries(formatter.formatToParts(time).map(part => [part.type, part.value]));
    return `${p.year}-${p.month}-${p.day}`;
  };
  const localMidnight = date => {
    const utc = Date.parse(date + 'T00:00:00Z');
    // Correct the UTC seed for the zone offset on that particular date,
    // including DST. Use wall time in a fixed locale, not the Node host zone.
    const wall = new Intl.DateTimeFormat('en-GB', { timeZone: zone, hourCycle: 'h23', hour: '2-digit', minute: '2-digit' });
    let at = utc;
    for (let i = 0; i < 3; i++) {
      const shift = utc - Date.parse(`${ymd(at)}T${wall.format(at)}:00Z`);
      if (!shift) break;
      at += shift;
    }
    return at;
  };
  const before = days => new Date(Date.parse(day + 'T00:00:00Z') - days * DAY).toISOString().slice(0, 10);
  const yesterday = before(1), week = before(6);
  const todayOrder = localMidnight(day), yesterdayOrder = localMidnight(yesterday), weekOrder = localMidnight(week);
  return ticket => {
    const at = Date.parse(reviewTime(ticket));
    if (!Number.isFinite(at)) return ['undated', -1];
    const date = ymd(at);
    if (date >= day) return ['today', todayOrder];
    if (date >= yesterday) return ['yesterday', yesterdayOrder];
    if (date >= week) return ['week', weekOrder];
    if (column !== 'done') return ['older', 0];
    const month = localMidnight(date.slice(0, 7) + '-01');
    return [`month:${month}`, month];
  };
}

export function scopedQueries({ records, sources, config, projectName, projectForPath, projectTicket }) {
  const machineOf = t => {
    if (primary(t)) return config.instance_name || 'this machine';
    const source = sources().find(s => s.id === t.source);
    return source?.name || posix.basename(source?.path || '') || t.source;
  };
  const facetValue = (t, key) => ({ project: projectName, agent: r => r.agent, epic: r => r.kind === 'epic' ? r.id : r.parent?.id, machine: machineOf })[key](t);
  const inventory = () => {
    const catalog = sources();
    return [...records.values()].filter(t => primary(t) ? !isArchived(t) : catalog.some(s => s.id === t.source && s.available));
  };
  const projectSnapshot = t => ({ ...projectTicket(t), project: projectForPath(t.path)?.name, execution_active: active(t) });
  const lookupRow = t => {
    const { id, title, status, kind, epic_execution, kontora, stage, pipeline, agent, path, parent } = t;
    return { source: folderOf(t), id, title, status, kind, epic_execution, kontora, stage, pipeline, agent, path,
      project: projectForPath(path)?.name, parent: parent ? { id: parent.id } : undefined, execution_active: active(t) };
  };

  function board(query, now = Date.now()) {
    checkFields(query, ['view', 'text', 'activity', 'activity_facets', ...facetKeys, 'flags', 'source', 'column', 'project_pick', 'agent_pick',
      'needs_input', 'state_pick', 'group_by', 'day', 'time_zone', 'retry', 'excluded', 'windows', 'projection']);
    assert.ok(['desktop', 'phone-home', 'phone-column'].includes(query.view));
    const grouped = query.view === 'phone-column';
    if (grouped) assert.ok(query.column && ['day', 'project'].includes(query.group_by));
    else assert.ok(!query.group_by && !query.day && !query.time_zone);
    assert.ok((query.windows?.length ?? 0) <= 128);
    for (const range of query.activity || []) checkActivityRange(range);
    const activityFacets = query.activity_facets;
    if (activityFacets != null) {
      assert.equal(query.view, 'desktop');
      assert.ok(typeof activityFacets === 'object' && !Array.isArray(activityFacets));
    }
    const activityRanges = Object.entries(activityFacets ?? {});
    assert.ok(activityRanges.length <= 32);
    for (const [key, range] of activityRanges) {
      assert.match(key, /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/);
      checkActivityRange(range);
    }
    const menuStatuses = [...new Set([...builtinStatuses, ...(config.custom_statuses || [])])];
    const all = inventory().filter(t => !passive(t));
    const extra = [...new Set(all.filter(t => !menuStatuses.includes(t.status) && (!primary(t) || active(t))).map(t => t.status))].sort();
    const columnKey = status => progressStatuses.includes(status) ? 'in_progress' : status;
    const columns = [...new Set(['open', 'in_progress', 'human_review', ...(config.custom_statuses || []), 'done', 'cancelled', ...extra])];
    const columnOf = t => columnKey(t.status);
    const sourceCounts = counter(), agentRunning = counter();
    const statusCounts = { in_progress: 0, todo: 0, paused: 0, done: 0, needsInput: 0 };
    let globalNeedsInput = 0;
    const inColumn = all.filter(t => !primary(t) || active(t) || menuStatuses.includes(t.status));
    for (const t of inColumn) {
      inc(sourceCounts, folderOf(t));
      if (executionSource(t) && t.kontora) {
        if (active(t)) { inc(statusCounts, 'in_progress'); if (primary(t) && t.agent) inc(agentRunning, t.agent); }
        else if (['todo', 'paused', 'done'].includes(t.status)) inc(statusCounts, t.status);
        if (t.waiting_for_input) inc(statusCounts, 'needsInput');
      }
      if (waiting(t)) globalNeedsInput++;
    }
    const inSource = inColumn.filter(t => !query.source || query.source === folderOf(t));
    const helpers = { executionActive: active, needsLiveInput: waiting, reviewFinishedAt: reviewTime, now };
    const inView = t => (!query.state_pick || cardStateKey(t, helpers) === query.state_pick) &&
      (!query.column || query.column.startsWith(':') || columnOf(t) === query.column) &&
      (!query.agent_pick || lower(t.agent) === lower(query.agent_pick));
    const withoutProject = inSource.filter(t => inView(t) && (!query.needs_input || waiting(t)) && matches(t, query, facetValue));
    const picked = t => !query.project_pick || projectName(t) === query.project_pick;
    const matched = withoutProject.filter(picked);
    const states = query.view === 'desktop' ? new Map(matched.map(t => [t, cardStateKey(t, helpers)])) : null;
    const byColumn = Object.fromEntries(columns.map(col => [col, listSort(matched.filter(t => columnOf(t) === col), col, states)]));
    const columnCounts = Object.fromEntries(columns.map(col => {
      const rows = byColumn[col];
      const counts = counter();
      if (query.view === 'phone-home' || (states && ['open', 'in_progress', 'human_review', 'done'].includes(col))) {
        for (const t of rows) inc(counts, cardStateKey(t, helpers));
      }
      const oldest = col === 'human_review' ? Math.min(...rows.map(t => Date.parse(reviewTime(t))).filter(Number.isFinite)) : Infinity;
      return [col, { total: rows.length, unfiltered: inSource.filter(t => columnOf(t) === col).length,
        ...(Object.keys(counts).length ? { states: counts } : {}),
        ...(col === 'done' ? { unmerged: rows.filter(t => t.merge_state === 'unmerged').length } : {}),
        ...(Number.isFinite(oldest) ? { oldest: new Date(oldest).toISOString() } : {}) }];
    }));
    const facets = Object.fromEntries([...facetKeys, 'is', 'project_pick'].map(key => [key, counter()]));
    if (activityFacets != null) facets.active = Object.fromEntries(activityRanges.map(([key]) => [key, 0]));
    const projectStatus = query.view === 'desktop' ? counter() : null;
    if (projectStatus) for (const t of inColumn) {
      const name = projectName(t);
      if (name && active(t)) (projectStatus[name] ||= {}).has_running = true;
    }
    const facetName = (t, key) => ['agent', 'epic', 'machine'].includes(key) ? lower(facetValue(t, key)) : projectName(t);
    for (const t of inColumn) for (const key of [...facetKeys, 'project_pick']) {
      const name = facetName(t, key);
      if (name) facets[key][name] = 0;
    }
    for (const t of inSource) {
      if (!inView(t) || !picked(t) || (query.needs_input && !waiting(t))) continue;
      if (activityRanges.length && matches(t, query, facetValue, 'active')) {
        const date = lastActivity(t);
        if (Number.isFinite(date)) for (const [key, range] of activityRanges) {
          if (ranged(date, range)) facets.active[key]++;
        }
      }
      for (const key of [...facetKeys, 'is']) {
        if (!matches(t, query, facetValue, key)) continue;
        if (key === 'is') {
          for (const flag of new Set([...flags, ...(query.flags || [])])) if (flagMatch(t, flag)) inc(facets.is, flag);
        }
        else {
          const name = facetName(t, key);
          if (!name) continue;
          inc(facets[key], name);
          if (key === 'project' && projectStatus) {
            const status = active(t) ? 'running' : t.status;
            if (['running', 'open', 'human_review'].includes(status)) inc(projectStatus[name] ||= {}, status);
          }
        }
      }
    }
    for (const t of withoutProject) if (projectName(t)) inc(facets.project_pick, projectName(t));

    const attention = query.view === 'phone-home' ? matched.filter(t => progressStatuses.includes(t.status) || (executionSource(t) && active(t))) : [];
    const attentionRank = t => waiting(t) ? 0 : active(t) ? 1 : t.status === 'paused' ? 2 : t.status === 'todo' ? 3 : 4;
    attention.sort((a, b) => attentionRank(a) - attentionRank(b) ||
      (attentionRank(a) < 2 ? millis(b.started_at) - millis(a.started_at) : 0) || compareIdentity(a, b));
    const rowsInColumn = key => Object.hasOwn(byColumn, key) ? byColumn[key] : [];
    const eligible = (grouped ? rowsInColumn(query.column) : []).filter(t => primary(t) && t.kontora === true && t.can_control !== false && !active(t) &&
      (t.status === 'open' ? !t.scheduled_at && t.kind !== 'epic' : t.status === 'human_review' && !passive(t)));
    const groups = new Map(), ticketGroups = new Map();
    if (grouped) {
      const groupOf = query.group_by === 'day' ? dayGrouper(query.day, query.time_zone, query.column) : t => [`project:${projectName(t)}`, 0];
      for (const t of rowsInColumn(query.column)) {
        const [key, order] = groupOf(t);
        ticketGroups.set(t, key);
        if (!groups.has(key)) groups.set(key, { key, order, rows: [] });
        groups.get(key).rows.push(t);
      }
    }
    const groupLabel = key => lower(key.replace(/^project:/, '')) || 'no project';
    const sortedGroups = [...groups.values()].sort((a, b) => b.order - a.order || order(groupLabel(a.key), groupLabel(b.key)) || order(a.key, b.key));
    if (query.projection != null) {
      assert.equal(query.projection, 'review_ids');
      assert.ok(query.view === 'desktop' || grouped);
      assert.ok(!query.column || query.column === 'human_review');
      assert.ok(!query.windows?.length && !query.retry && !query.excluded?.length && !activityFacets);
      const ids = [], reviewGroups = [];
      let bytes = 0;
      for (const { key, order, rows } of grouped ? sortedGroups : [{ rows: rowsInColumn('human_review') }]) {
        const start = ids.length;
        for (const t of rows) {
          if (!primary(t) || !t.id) continue;
          ids.push(t.id);
          bytes += Buffer.byteLength(t.id);
        }
        if (grouped && ids.length > start) {
          reviewGroups.push({ key, order, count: ids.length - start });
          bytes += Buffer.byteLength(key);
        }
        if (ids.length > 10_000 || bytes > (1 << 20)) return { paged: true };
      }
      return { review_ids: ids, ...(reviewGroups.length && { groups: reviewGroups }) };
    }
    const special = { ':input': attention.filter(waiting), ':progress': attention.filter(t => !waiting(t)),
      ':results': columns.flatMap(col => byColumn[col]), ':eligible': eligible };
    const seen = new Set();
    let stale = false;
    const windows = (query.windows || []).map(window => {
      checkFields(window, ['column', 'group', 'limit', 'continue']);
      const { column, group, limit } = window;
      assert.ok(typeof column === 'string' && column && Number.isInteger(limit) && limit >= 1 && limit <= 100);
      assert.ok(grouped ? column === query.column || column === ':eligible' : !group, 'Board window does not match the view');
      assert.ok(!seen.has(`${column}\0${group || ''}`), 'Duplicate board window');
      seen.add(`${column}\0${group || ''}`);
      const resolved = group === ':first' ? sortedGroups[0]?.key : group;
      const candidates = Object.hasOwn(special, column) ? special[column] : rowsInColumn(column);
      const rows = group ? candidates.filter(t => groups.get(resolved)?.rows.includes(t)) : candidates;
      const key = pageKey(query, column, group);
      const offset = pageOffset(window.continue, key);
      const includeGroups = grouped && column === query.column && !group;
      const snapshot = createHash('sha256').update(stableJSON([resolved || '', rows.map(t =>
        includeGroups ? [folderOf(t), t.id, ticketGroups.get(t)] : [folderOf(t), t.id])])).digest();
      stale ||= !!window.continue && window.continue !== continuation(key, offset, snapshot);
      const page = rows.slice(offset, offset + limit);
      return { column, ...(group ? { group } : {}), total: rows.length,
        tickets: page.map(projectSnapshot),
        ...(includeGroups && page.length ? { ticket_groups: page.map(t => ticketGroups.get(t)) } : {}),
        ...(offset + limit < rows.length ? { continue: continuation(key, offset + limit, snapshot) } : {}) };
    });
    if (stale) return { stale };
    columnCounts[':input'] = { total: special[':input'].length };
    columnCounts[':progress'] = { total: special[':progress'].length };
    return { windows, columns: columnCounts, statuses: extra, sources: sources(), source_counts: sourceCounts,
      status_counts: statusCounts, agent_running: agentRunning, facets, total: matched.length,
      ...(projectStatus && Object.keys(projectStatus).length ? { project_status: projectStatus } : {}),
      needs_input: matched.filter(waiting).length, global_needs_input: globalNeedsInput, eligible: eligible.length,
      eligible_excluded: eligible.filter(t => query.excluded?.includes(t.id)).map(t => t.id),
      project_pick_total: withoutProject.length, ...(groups.size ? { groups: sortedGroups.map(({ key, order, rows }) => ({ key, order, count: rows.length })) } : {}) };
  }

  const archiveRows = () => [...records.values()].filter(t => primary(t) && isArchived(t)).map(t => {
    const began = Date.parse(t.history?.find(run => run.started_at)?.started_at);
    const ended = Date.parse(t.history?.findLast(run => run.completed_at)?.completed_at);
    const { id, title, pipeline, agent, branch, path, archived_at, archived_by } = t;
    return { id, title, pipeline, agent, branch, path, archived_at, archived_by,
      project: projectName(t), status: t.archived_from ?? (['archived', 'closed'].includes(t.status) ? '' : t.status),
      wall_seconds: t.wall_seconds ?? Math.max(0, Math.floor((ended - began) / 1000) || 0) };
  });

  function archive(query) {
    checkFields(query, ['text', 'tokens', 'status', 'project', 'pipeline', 'agent', 'cutoff_ms', 'sort_key', 'sort_dir', 'offset', 'limit', 'pages', 'revisions', 'snapshot']);
    const { offset = 0, limit = 100, sort_key = 'archived', sort_dir = 'desc' } = query;
    assert.ok(Number.isInteger(offset) && offset >= 0 && Number.isInteger(limit) && limit >= 0 && limit <= 100);
    const rows = archiveRows();
    const status = row => row.status || 'unknown';
    const field = (row, key) => key === 'status' ? status(row) : row[key];
    const tokens = ['project', 'agent', 'pipeline', 'status', 'branch'];
    const facets = Object.fromEntries(['status', 'project', 'pipeline', 'agent'].map(key =>
      [key, [...new Set(rows.map(row => field(row, key)).filter(Boolean))].sort()]));
    const filtered = rows.filter(row => ['status', 'pipeline', 'agent'].every(key => !query[key] || query[key] === 'all' || query[key] === field(row, key)) &&
      (!query.project || row.project === query.project) && (query.cutoff_ms == null || Date.parse(row.archived_at) >= query.cutoff_ms) &&
      tokens.every(key => matchesTerms(query.tokens?.filter(term => term.key === key), field(row, key), key === 'project')) &&
      includesText([row.id, row.title, row.branch, row.project, row.agent], query.text));
    const sortValue = row => sort_key === 'archived' ? millis(row.archived_at) : sort_key === 'wall' ? row.wall_seconds : lower(field(row, sort_key));
    filtered.sort((a, b) => (sort_dir === 'asc' ? 1 : -1) * order(sortValue(a), sortValue(b)) || order(lower(a.id), lower(b.id)));
    const meta = { total: rows.length, shown: filtered.length, facets };
    if (!query.pages) return { tickets: filtered.slice(offset, offset + (limit || 100)), ...meta };
    assert.ok(Number.isInteger(query.pages) && query.pages >= 1 && query.pages <= 20 && offset % 100 === 0 && limit === 100);
    if (query.revisions) assert.equal(query.revisions.length, query.pages);
    const { pages: count, revisions, snapshot: expected, offset: start, ...scope } = query;
    const hash = value => createHash('sha256').update(stableJSON(value)).digest('hex');
    const snapshot = hash([scope, meta, filtered]);
    if (expected && expected !== snapshot) return { stale: true };
    const pages = [];
    let next = start;
    while (next < filtered.length && pages.length < count) {
      const tickets = filtered.slice(next, next + 100);
      const revision = hash([scope, next, tickets]);
      pages.push({ offset: next, revision, ...(revisions?.[pages.length] === revision ? { unchanged: true } : { tickets }) });
      next += tickets.length;
    }
    return { ...meta, snapshot, pages, next_offset: next < filtered.length ? next : 0 };
  }

  function lookup(query) {
    const all = inventory();
    switch (query.mode) {
      case 'search': {
        checkFields(query, ['mode', 'scope', 'query', 'filters', 'limit', 'epic_id']);
        assert.ok(['all', 'primary', 'epic_candidates'].includes(query.scope));
        assert.ok(Number.isInteger(query.limit) && query.limit >= 1 && query.limit <= 40);
        const filters = query.filters || {};
        checkFields(filters, [...facetKeys, 'is', 'active']);
        const text = lower(query.query?.trim());
        const criteria = { ...filters, text, flags: filters.is,
          activity: filters.active?.map(({ start, end }) => ({ from_ms: start, to_ms: end })) };
        const hits = all.filter(t => !isArchived(t) && (query.scope === 'all' || primary(t)) &&
          (query.scope !== 'epic_candidates' || (t.can_control !== false && t.kind !== 'epic' && t.parent?.id !== query.epic_id)) &&
          matches(t, criteria, facetValue, '', [t.stage, t.agent]));
        const rank = t => active(t) ? 0 : t.status === 'paused' ? 1 : t.status === 'todo' ? 2 : 3;
        hits.sort((a, b) => Number(lower(b.id) === text) - Number(lower(a.id) === text) || rank(a) - rank(b) ||
          (lastActivity(b) - lastActivity(a)) || order(a.title, b.title) || order(a.id, b.id) || compareIdentity(a, b));
        return { tickets: hits.slice(0, query.limit).map(lookupRow), total: hits.length };
      }
      case 'refs': {
        checkFields(query, ['mode', 'refs']);
        assert.ok(query.refs.length > 0 && query.refs.length <= 64);
        const seen = new Set();
        return { tickets: query.refs.flatMap(ref => {
          checkFields(ref, ['source', 'id']);
          assert.ok(ref.source && ref.id);
          const key = `${ref.source}/${ref.id}`;
          const t = records.get(key);
          if (!t || seen.has(key) || (!primary(t) && !all.includes(t))) return [];
          seen.add(key);
          return [lookupRow(primary(t) && isArchived(t) ? { ...t, status: 'archived' } : t)];
        }) };
      }
      case 'aggregates': {
        checkFields(query, ['mode']);
        const statuses = counter(), projects = counter(), agents = counter();
        for (const t of all) {
          const running = active(t) && !passive(t);
          if (!primary(t) || (!running && !builtinStatuses.includes(t.status) && !config.custom_statuses?.includes(t.status))) continue;
          if (t.kontora) {
            inc(statuses, t.status);
            if (running && t.agent) inc(agents, t.agent);
          }
          const name = projectForPath(t.path)?.name;
          if (name) {
            const project = projects[name] ||= { total: 0, running: 0 };
            project.total++;
            if (running) project.running++;
          }
        }
        return { aggregates: { statuses, projects, agents } };
      }
      case 'epics':
        checkFields(query, ['mode']);
        return { epics: all.filter(t => primary(t) && t.kind === 'epic').sort((a, b) => order(a.id, b.id)).map(t => epic(t, false)) };
      case 'epic': {
        checkFields(query, ['mode', 'epic_id']);
        const t = all.find(t => primary(t) && t.kind === 'epic' && t.id === query.epic_id);
        return t ? { epic: epic(t, true) } : {};
      }
      default: assert.fail(`Unexpected lookup mode: ${query.mode}`);
    }
  }

  function epic(t, withChildren) {
    const children = [...records.values()].filter(child => primary(child) && child.parent?.id === t.id && child.kind !== 'epic' && !isArchived(child));
    const childOrder = new Map((t.child_order || []).map((id, i) => [id, i]));
    children.sort((a, b) => (childOrder.get(a.id) ?? Infinity) - (childOrder.get(b.id) ?? Infinity) ||
      order(a.created_at, b.created_at) || order(a.id, b.id));
    const counts = counter();
    for (const child of children) inc(counts, child.status);
    const ref = child => child && ({ id: child.id, ...(withChildren && { title: child.title, status: child.status, source: folderOf(child) }) });
    const next = children.find(active) || children.find(child => child.status === 'todo');
    const holder = children.find(child => child.status === 'human_review') || children.find(child => child.status === 'paused');
    return { ticket: projectSnapshot(t), counts, active_count: children.filter(active).length,
      meter: children.slice(0, 14).map(child => child.status), next: ref(next), holder: ref(holder),
      ...(withChildren ? { children: children.map(child => ({ ...projectSnapshot(child),
        stage_index: (child.stages?.indexOf(child.stage) ?? -1) + 1, stage_count: child.stages?.length,
        started_at: child.history?.[0]?.started_at ?? child.started_at,
        completed_at: !active(child) ? child.finished_at || child.history?.findLast(run => run.completed_at)?.completed_at : undefined })) } : {}) };
  }

  return { board, archive, archiveCount: () => ({ count: archiveRows().length }), lookup };
}
