import { formatRunSeconds } from './format.js';
import { layoutWorkflowGraph } from './workflow_layout.js';

const failurePorts = new Set(['fail', 'failed', 'exhausted', 'timeout']);
const edgeKey = ({ from, port, to }) => JSON.stringify([from, port, to]);
const types = { agent: 'agent', artifact: 'artifact', check: 'check', action: 'action', condition: 'if', loop: 'loop', wait: 'wait', end: 'end' };
const executable = new Set(['agent', 'artifact', 'check', 'action']);
export const workflowExecutable = type => executable.has(type);
const descriptions = {
  agent: 'Runs the configured agent in the ticket worktree.',
  artifact: 'Builds an offline page without replacing the preceding work result.',
  check: 'Runs the configured command. Exit code 0 passes; any other exit code fails.',
  action: 'Runs the configured plugin action and follows the port it returns. Errors and timeouts pause without taking an edge.',
  condition: 'Compares one field from the last work result.',
  loop: 'Allows a set number of repeats per execution. Restarting at entry resets the count.',
};

function time(value) {
  return value && !value.startsWith('0001-') ? Date.parse(value) : NaN;
}

export function workflowDuration(seconds, compact = false) {
  const s = Math.max(0, Math.floor(seconds));
  if (s >= 3600) return Math.floor(s / 3600) + 'h' + (!compact && s % 3600 >= 60 ? ' ' + Math.floor(s % 3600 / 60) + 'm' : '');
  if (s >= 60) return Math.floor(s / 60) + 'm' + (!compact && s % 60 ? ' ' + s % 60 + 's' : '');
  return s + 's';
}

export function workflowDeadline(wait, now, compact = false) {
  const deadline = time(wait?.deadline);
  if (!Number.isFinite(deadline)) return '';
  return deadline > now ? workflowDuration((deadline - now) / 1000, compact) + ' left' : 'deadline passed';
}

export function isPluginWaitKind(kind) {
  return typeof kind === 'string' && kind.includes('/');
}

export const pluginWaitDescription = 'Polls the plugin and follows any port it returns. Temporary errors keep polling. A permanent error pauses the ticket. At the deadline, the workflow takes `timeout` if the last completed probe succeeded. If it failed or none completed, the ticket pauses.';

export function workflowWaitOutput(wait) {
  const output = wait.output || '';
  const summary = isPluginWaitKind(wait.kind) ? wait.probe_summary || '' : '';
  if (!summary) return ['', output];
  if (output === summary) return [summary, ''];
  const prefix = summary + '\n';
  return [summary, output.startsWith(prefix) ? output.slice(prefix.length) : output];
}

export function workflowWaitFacts(wait) {
  if (!wait) return [];
  const [summary, output] = workflowWaitOutput(wait);
  return [
    ['wait', [wait.kind, wait.id].filter(Boolean).join(' · ')], ['phase', [wait.phase, wait.disarmed && 'disarmed'].filter(Boolean).join(' · ')],
    ['visit', wait.visit_id], ['invocation', wait.invocation_id], ['polls', wait.poll_count || 0],
    ...['requested_at', 'until', 'deadline', 'next_poll'].filter(k => Number.isFinite(time(wait[k]))).map(k => [k.replaceAll('_', ' '), wait[k]]),
    ['poll interval', wait.poll && workflowDuration(wait.poll / 1e9)],
    ['summary', summary], ['probe error', wait.probe_error], ['output', output],
    ...['command', 'next', 'log_path', 'repository', 'branch', 'environment', 'required_commit'].map(k => [k.replaceAll('_', ' '), wait[k]]),
    ['output truncated', wait.output_truncated && 'yes'], ['receipt', wait.receipt?.id], ['request', wait.receipt?.request_id],
    ['reason', wait.receipt?.reason], ['commit', wait.receipt?.commit], ['accepted', wait.receipt?.accepted_at],
  ].filter(([, value]) => value || value === 0);
}

function attemptState(outcome) {
  if (outcome === 'complete' || outcome === 'released') return 'done';
  if (outcome === 'disarmed') return 'disarmed';
  if (outcome === 'waiting' || outcome === 'running') return 'current';
  if (['failed', 'blocked', 'protocol_error', 'timeout'].includes(outcome)) return 'failed';
  return 'idle';
}

function visitDuration(attempts) {
  return attempts.reduce((sum, a) => sum + (a.seconds || 0), 0);
}

function measuredCost(items) {
  const tracked = items.filter(a => a.usd !== undefined);
  if (!tracked.length) return '';
  const amounts = tracked.map(a => /^(\d+)(?:\.(\d+))?$/.exec(a.usd)).filter(Boolean);
  if (!amounts.length) return 'unknown';
  const suffix = amounts.length < tracked.length ? '+' : '';

  // Sum the API's decimal amounts exactly, then round the subtotal for display.
  const scale = amounts.reduce((max, [, , fraction = '']) => Math.max(max, fraction.length), 4);
  const units = amounts.reduce((sum, [, whole, fraction = '']) => sum + BigInt(whole + fraction.padEnd(scale, '0')), 0n);
  const subCentStep = 10n ** BigInt(scale - 4);
  if (units > 0n && units < subCentStep) return '<$0.0001' + suffix;
  const subCent = units > 0n && units < 100n * subCentStep;
  const places = subCent ? 4 : 2;
  const step = subCent ? subCentStep : 100n * subCentStep;
  const rounded = String((units + step / 2n) / step).padStart(places + 1, '0');
  return '$' + rounded.slice(0, -places) + '.' + rounded.slice(-places) + suffix;
}

function metrics(seconds, attempts) {
  return [seconds > 0 && workflowDuration(seconds), measuredCost(attempts)].filter(Boolean).join(' · ');
}

function resultLabel(result, attempt) {
  if (result.verdict) return 'verdict ' + result.verdict;
  if (Number.isInteger(result.exit_code)) return 'exit ' + result.exit_code;
  return attempt > 1 ? 'attempt ' + attempt : '';
}

function addVisit(groups, node, key, id) {
  if (!groups.has(node)) groups.set(node, new Map());
  const visits = groups.get(node);
  if (!visits.has(key)) visits.set(key, { key, id, attempts: [] });
  return visits.get(key);
}

function declaredWaitPorts(execution, routing) {
  const waits = new Map();
  for (const wait of execution.wait_history || []) {
    if (wait.invocation_id || (!isPluginWaitKind(wait.kind) && !['human', 'deployment'].includes(wait.kind))) continue;
    if (!waits.has(wait.node_id)) waits.set(wait.node_id, []);
    waits.get(wait.node_id).push(wait);
  }
  const ports = new Map();
  for (const [node, history] of waits) {
    // Declared waits reuse the preceding visit ID. Match departures only when the trace accounts for every wait.
    const departures = isPluginWaitKind(history[0].kind) ? routing.get(node) : routing.get(node)?.filter(e => ['released', 'timeout'].includes(e.port));
    if (departures?.length === history.length) history.forEach((wait, i) => ports.set(wait.id, departures[i].port));
  }
  return ports;
}

function recordedVisits(execution, runs, liveExecutable, startedAt, runCost, now, routing) {
  const groups = new Map();
  if (!execution?.execution_id) return groups;
  let order = 0;
  for (const row of runs) {
    const h = row.history;
    const a = h.visit_attempt || 1;
    const seconds = (time(h.completed_at) - time(h.started_at)) / 1000;
    const visit = addVisit(groups, h.stage, h.node_visit_id, h.node_visit_id);
    visit.order ||= ++order;
    visit.attempts.push({
      key: row.key, row, number: a, continuation: h.continuation, outcome: h.run_outcome || 'unverified',
      state: attemptState(h.run_outcome), result: resultLabel(h, a), verdict: h.verdict, reason: h.outcome_reason || h.summary,
      hasTime: seconds >= 0,
      // A null estimate is unpriced; an absent cost row is not tracked here.
      seconds: seconds > 0 ? seconds : 0, usd: row.imported ? undefined : runCost?.(row.historyIndex)?.cost_usd,
    });
  }
  if (liveExecutable && execution.visit_id) {
    const a = (execution.attempt || 0) + 1;
    const visit = addVisit(groups, execution.current_node, execution.visit_id, execution.visit_id);
    visit.order ||= ++order;
    visit.attempts.push({
      key: 'live', number: a, continuation: execution.continuation, outcome: 'running', state: 'current', result: 'attempt ' + a,
      duration: formatRunSeconds(Math.max(0, (now - time(startedAt)) / 1000)),
    });
  }
  const waitPorts = declaredWaitPorts(execution, routing);
  for (const wait of [...(execution.wait_history || []), execution.wait].filter(Boolean)) {
    if (!wait.node_id) continue;
    // A declared wait uses the preceding executable's visit ID. Its own ID distinguishes repeat waits.
    const visit = wait.invocation_id && groups.get(wait.node_id)?.get(wait.visit_id);
    if (visit) {
      const attempt = visit.attempts.find(a => a.row?.history.invocation_id === wait.invocation_id);
      if (attempt) { attempt.wait = wait; continue; }
    }
    const current = wait === execution.wait;
    const port = waitPorts.get(wait.id);
    const outcome = current ? (wait.disarmed ? 'disarmed' : wait.phase === 'pending' ? 'waiting' : wait.phase || 'waiting')
      : wait.receipt ? 'released' : port || 'retained';
    const state = current ? (wait.disarmed ? 'disarmed' : 'current')
      : isPluginWaitKind(wait.kind) && port ? (failurePorts.has(port) ? 'failed' : 'done') : attemptState(outcome);
    addVisit(groups, wait.node_id, wait.id, wait.id).attempts.push({
      key: wait.id, number: 1, wait, outcome, state,
      result: current ? workflowDeadline(wait, now) : wait.receipt?.id,
    });
  }
  return groups;
}

function configRows(node, ports, wait) {
  const config = [
    [node.type === 'artifact' ? 'template' : 'stage', node.template], ['style', node.style], ['runtime', node.runtime], ['format', node.format],
    ['agent', node.agent], ['verdicts', node.verdicts?.join(', ')],
    ['command', node.command], ['timeout', node.timeout], ['when', node.when && conditionLabel(node)],
    ['max', node.type === 'loop' ? node.max : null], ['mode', node.mode], ['poll', node.poll], ['environment', node.environment],
    ['deadline', Number.isFinite(time(wait?.deadline)) ? wait.deadline : ''], ['evidence', node.handoff],
    ['wake', node.wake && `max ${node.wake.max}, check timeout ${node.wake.check_timeout}`], ['status', node.status],
  ].filter(([, value]) => value || value === 0);
  if (ports.length) config.push(['ports', ports.map(edge => `${edge.port} → ${edge.to}`).join('\n')]);
  return config;
}

export function conditionLabel(node) {
  const when = node.when;
  if (!when) return '';
  const format = value => typeof value === 'string' ? JSON.stringify(value) : String(value);
  if (Array.isArray(when.in)) return `${when.field} in [${when.in.map(format).join(', ')}]`;
  if (when.not_equals != null) return `${when.field} != ${format(when.not_equals)}`;
  if (when.equals != null) return `${when.field} = ${format(when.equals)}`;
  return '';
}

function description(node, released) {
  if (node.type === 'condition' && node.command) return 'Runs the command. Exit code 0 selects true, and exit code 1 selects false. Other exits, timeouts, and runner errors pause without taking an edge.';
  if (node.type === 'end') return 'Ends the workflow with ticket status ' + node.status + '.';
  if (node.type === 'wait') {
    if (node.mode === 'human') return 'Waits for a person to release it.' + (released ? ' Release from the band above the tabs.' : '');
    if (node.mode === 'deployment') return 'Waits for a deployment receipt' + (node.environment ? ' for ' + node.environment : '') + '.';
    if (isPluginWaitKind(node.mode)) return pluginWaitDescription;
  }
  return descriptions[node.type] || '';
}

const plural = (count, noun) => `${count} ${noun}${count === 1 ? '' : 's'}`;
const readableVerdict = verdict => verdict?.replaceAll('_', ' ') || '';

export function workflowShortID(id) {
  return id?.length > 16 ? id.slice(0, 8) + '…' + id.slice(-5) : id || '';
}

function traceResult(attempt) {
  return readableVerdict(attempt.verdict) || (Number.isInteger(attempt.row?.history.exit_code) ? attempt.result : attempt.outcome.replaceAll('_', ' '));
}

function buildTrace(transitions, routing, execution, nodes, visits, loops, running) {
  const matched = new Map(), unmatchedRuns = [];
  let runCount = 0, seconds = 0, steps = 0, hasTime = false;
  for (const [id, group] of visits) {
    const ordered = [...group.values()].filter(v => v.order);
    steps += ordered.length;
    const recorded = ordered.filter(v => v.attempts.at(-1)?.key !== 'live');
    const departures = routing.get(id) || [];
    // The trace has no visit IDs. Only pair departures and visits when their counts agree.
    const canMatch = departures.length === recorded.length;
    if (canMatch) departures.forEach((e, i) => matched.set(e, recorded[i]));
    for (const visit of ordered) {
      const attempts = visit.attempts.filter(a => a.row);
      runCount += attempts.length;
      seconds += visitDuration(attempts);
      hasTime ||= attempts.some(a => a.hasTime);
      if (!canMatch || visit.attempts.at(-1)?.key === 'live') unmatchedRuns.push(...attempts.map(a => a.row));
    }
  }
  let decisions = 0;
  const rows = transitions.map((edge, key) => {
    const node = nodes.get(edge.from), visit = matched.get(edge), attempt = visit?.attempts.at(-1);
    const type = node?.type;
    if (type === 'loop' || type === 'condition') decisions++;
    const limit = loops.get(edge.from)?.max || node?.max;
    const result = attempt ? traceResult(attempt) : type === 'loop' && Number.isInteger(edge.loop_count) ?
      (limit ? `${edge.loop_count} of ${limit} used` : `${edge.loop_count} used`) : workflowExecutable(type) ? '' : type || '';
    return { ...edge, key, type, result, order: visit?.order, verdict: attempt?.verdict,
      state: attempt?.state === 'failed' || (type !== 'action' && failurePorts.has(edge.port)) ? 'failed' : 'done',
      duration: visit?.attempts.some(a => a.hasTime) ? formatRunSeconds(visitDuration(visit.attempts)) : '' };
  });
  const current = execution?.current_node;
  const live = visits.get(current)?.get(execution?.visit_id);
  const attempt = live?.attempts.at(-1);
  if (running && current) rows.push({ key: 'live', from: current, state: 'current', order: attempt?.key === 'live' ? live.order : null,
    result: attempt?.key === 'live' ? `running · attempt ${attempt.number}` : 'running', duration: attempt?.duration });

  let workingOn;
  if (attempt?.key === 'live') {
    let target = current;
    const override = execution.overrides?.at(-1)?.revision || 0;
    for (let i = transitions.length - 1; i >= 0; i--) {
      const edge = transitions[i];
      if (edge.to !== target || edge.revision < override) break;
      // A page is its own run, but not the work the next agent acts on.
      if (nodes.get(edge.from)?.type === 'artifact') {
        if (edge.port !== 'complete' && edge.port !== 'failed') break;
        target = edge.from;
        continue;
      }
      if (workflowExecutable(nodes.get(edge.from)?.type) || matched.has(edge)) {
        const previous = matched.get(edge)?.attempts.at(-1);
        if (previous?.reason) workingOn = { node: edge.from, revision: edge.revision, reason: previous.reason, verdict: readableVerdict(previous.verdict) };
        break;
      }
      target = edge.from;
    }
  }
  const runLabel = plural(runCount, 'run');
  const duration = hasTime ? formatRunSeconds(seconds) : '';
  unmatchedRuns.sort((a, b) => a.historyIndex - b.historyIndex);
  return { rows, unmatchedRuns, steps, workingOn, runLabel, duration, decisions: plural(decisions, 'decision') };
}

export function buildWorkflowGraph(definition, execution, runs, { now, running, paused, startedAt, agent, runCost, releaseAvailable }) {
  const configured = definition?.nodes || [];
  const byID = new Map(configured.map(node => [node.id, node]));
  const transitions = execution?.transitions || [];
  const wait = execution?.wait;
  const reached = new Set(execution?.current_node ? [execution.current_node] : []);
  const recordedEdges = new Map(), routing = new Map(), ports = new Map();
  for (const e of transitions) {
    reached.add(e.from);
    reached.add(e.to);
    const key = edgeKey(e);
    const seen = recordedEdges.get(key);
    recordedEdges.set(key, { count: (seen?.count || 0) + 1, revision: e.revision });
    if (!routing.has(e.from)) routing.set(e.from, []);
    routing.get(e.from).push(e);
  }
  const liveExecutable = running && workflowExecutable(byID.get(execution?.current_node)?.type);
  const visits = recordedVisits(execution, runs, liveExecutable, startedAt, runCost, now, routing);
  for (const group of visits.values()) {
    for (const visit of group.values()) visit.attempts.sort((a, b) => a.number - b.number);
  }
  const loops = new Map((execution?.loops || []).map(loop => [loop.node_id, loop]));
  const trace = buildTrace(transitions, routing, execution, byID, visits, loops, running);
  const collapsed = new Map();
  const edges = [], visibleEdges = new Set();
  const left = workflowDeadline(wait, now, true);
  for (const e of definition?.edges || []) {
    const edge = { from: e.from.node, port: e.from.port, to: e.to };
    const record = recordedEdges.get(edgeKey(edge)), count = record?.count || 0;
    const next = edge.from === execution?.current_node && (liveExecutable || wait?.node_id === edge.from && !wait.disarmed && wait.phase === 'pending');
    const source = byID.get(edge.from), target = byID.get(edge.to);
    const state = count ? (source?.type !== 'action' && failurePorts.has(edge.port) ? 'fail' : 'taken') : next ? 'next' : 'idle';
    const pauses = target?.type === 'end' && target.status === 'paused';
    if (!ports.has(edge.from)) ports.set(edge.from, []);
    ports.get(edge.from).push({ ...edge, state, next, pauses, revision: record?.revision });
    if (!source || !target) continue;
    if (pauses && !count) {
      if (!collapsed.has(edge.from)) collapsed.set(edge.from, []);
      collapsed.get(edge.from).push({ port: edge.port, to: edge.to, state });
    } else {
      const key = edgeKey(edge);
      visibleEdges.add(key);
      edges.push({ ...edge, key, count, state, quiet: edge.port === 'complete' && count <= 1,
        label: edge.port + (count > 1 ? ' ×' + count : '') + (state === 'next' && edge.port === 'timeout' && left.endsWith(' left') ? ' · ' + left.slice(0, -5) : ''),
      });
    }
  }
  const nodes = configured.map(node => {
    const current = node.id === execution?.current_node;
    const waiting = current && wait?.node_id === node.id;
    const atCommandCondition = current && node.type === 'condition' && !!node.command;
    const evaluating = atCommandCondition && running;
    const loop = loops.get(node.id);
    const decisions = routing.get(node.id) || [];
    const lastEdge = decisions.at(-1);
    const used = loop?.used ?? 0, max = loop ? loop.max || '?' : node.max;
    const usedLabel = `${used} of ${max} used`;
    const visitsByID = visits.get(node.id);
    const atExecutable = current && !running && workflowExecutable(node.type) && !visitsByID?.get(execution.visit_id)?.attempts.length;
    const nodeVisits = [...(visitsByID?.values() || [])];
    const attempts = nodeVisits.flatMap(v => v.attempts);
    const last = attempts.at(-1), lastVisit = nodeVisits.at(-1);
    const live = last?.key === 'live';
    const verdict = readableVerdict(last?.verdict);
    const order = nodeVisits.map(v => v.order).filter(Boolean);
    const nodePorts = ports.get(node.id) || [];
    const routeState = lastEdge ? (node.type !== 'action' && failurePorts.has(lastEdge.port) ? 'failed' : 'done') : null;
    const sink = node.type === 'end' && node.status === 'paused';
    const visited = reached.has(node.id) || !!nodeVisits.length || !!loop?.used;
    const state = waiting ? (wait.disarmed ? 'disarmed' : 'current') : evaluating ? 'current' : (atCommandCondition || atExecutable) ? 'reached' :
      loop?.exhausted ? 'failed' : node.type === 'end' && visited ? (sink ? 'failed' : 'done') :
      (last?.state !== 'idle' && last?.state) || routeState || (visited ? 'reached' : 'idle');
    const status = waiting ? (wait.disarmed ? 'disarmed' : wait.phase === 'pending' ? 'waiting' : wait.phase || 'waiting') :
      evaluating ? 'evaluating' : atCommandCondition ? (paused ? 'paused · no edge taken' : 'at cursor') :
      atExecutable ? (paused ? 'paused' : 'at cursor') :
      node.type === 'loop' && visited ? (loop?.exhausted ? 'exhausted' : usedLabel) :
      node.type === 'condition' && lastEdge ? 'took ' + lastEdge.port :
      nodeVisits.length > 1 ? nodeVisits.length + ' visits' : last?.verdict || last?.outcome.replaceAll('_', ' ') || (visited ? current && node.type !== 'end' ? 'at cursor' : 'reached' : 'not reached');
    const details = waiting ? [wait.kind, workflowDeadline(wait, now, true)].filter(Boolean).join(' · ') :
      node.type === 'loop' ? usedLabel : node.type === 'condition' ? (node.command || conditionLabel(node)) : node.type === 'end' ? (!sink ? node.status : '') :
      [nodeVisits.length > 1 ? nodeVisits.length + ' visits' : last?.verdict,
        metrics(last?.verdict && nodeVisits.length === 1 ? 0 : visitDuration(attempts), attempts)].filter(Boolean).join(' · ');
    const duration = live ? last.duration : attempts.some(a => a.hasTime) ? formatRunSeconds(visitDuration(attempts)) : '';
    const detail = live ? `running · attempt ${last.number}` : verdict && verdict !== 'approved' ? verdict :
      workflowExecutable(node.type) ? [types[node.type], last?.row?.history.agent || (current && agent) || node.agent].filter(Boolean).join(' · ') : details;
    const visitTime = live ? last.duration : lastVisit?.attempts.some(a => a.hasTime) ? formatRunSeconds(visitDuration(lastVisit.attempts)) : '';
    const step = lastVisit?.order ? [live ? `Step ${lastVisit.order}` : `Step ${lastVisit.order} of ${trace.steps}`,
      live && `attempt ${last.number}`, visitTime && `${live ? 'running for' : 'ran for'} ${visitTime}`, !live && traceResult(last)].filter(Boolean).join(' · ') : '';
    const config = configRows(node, nodePorts, waiting ? wait : last?.wait);
    const facts = configRows({ ...node, template: last?.row?.history.template || (live && execution?.current_template) || node.template,
      agent: last?.row?.history.agent || (live && agent) || node.agent }, [], waiting ? wait : last?.wait);
    if (lastVisit?.order) {
      facts.push(['visit', `${lastVisit.order} · attempt ${last.number}`, workflowShortID(lastVisit.id)]);
      if (live) {
        const incoming = transitions.at(-1);
        const budget = loops.get(incoming?.from);
        if (incoming?.to === node.id && incoming.port === 'repeat' && budget?.max && Number.isInteger(incoming.loop_count)) {
          facts.push(['budget', `${incoming.from} · ${incoming.loop_count} of ${budget.max} used`]);
        }
      } else {
        facts.push(['result', traceResult(last)]);
      }
      const cost = measuredCost([last]);
      if (cost) facts.push(['cost', cost]);
    }
    const showVisits = nodeVisits.length > 1 || nodeVisits.some(v => !v.order || v.attempts.length > 1 || v.attempts.some(a => a.wait));
    return { ...node, typeLabel: types[node.type] || node.type, state, statusLabel: status,
      sub: details, counter: `${used}/${max}`, current, sink, exits: collapsed.get(node.id) || [], ports: nodePorts,
      order, duration, detail, verdict, live, step, last, showVisits, routed: lastEdge ? 'took ' + lastEdge.port : '', exhausted: !!loop?.exhausted,
      config, facts,
      description: description(node, waiting && releaseAvailable),
      visits: nodeVisits.map(visit => ({ ...visit,
        meta: metrics(visitDuration(visit.attempts), visit.attempts),
        attempts: visit.attempts.map(a => ({ ...a, meta: metrics(a.seconds, [a]), evidence: workflowWaitFacts(a.wait) })),
      })),
      decisions: ['condition', 'loop'].includes(node.type) ? decisions.map((e, i) => ({
        key: i, revision: e.revision, port: e.port, to: e.to, tone: failurePorts.has(e.port) ? 'failed' : 'done',
        result: node.type === 'loop' && Number.isInteger(e.loop_count) ? `${e.loop_count} used` :
          e.evaluation_id ? `evaluation ${e.evaluation_id}` : '',
      })) : [],
    };
  });
  const visible = new Set(edges.flatMap(e => [e.from, e.to]));
  const canvas = layoutWorkflowGraph(definition?.entry, nodes.filter(n => !n.sink || reached.has(n.id) || visible.has(n.id) || n.id === definition?.entry), edges);
  return { ...canvas, current: execution?.current_node, entry: definition?.entry, trace,
    inspection: [...new Set([...collapsed.values()].flat().map(e => e.to))].join(', '),
    unmatched: transitions.some(e => !visibleEdges.has(edgeKey(e))),
  };
}
