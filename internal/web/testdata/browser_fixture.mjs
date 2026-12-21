import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { createServer } from 'node:http';
import { posix } from 'node:path';
import * as yaml from '../static/vendor/yaml@2.9.1/yaml.mjs';
import { isArchived, scopedQueries } from './browser_queries.mjs';

export const boardQueryPath = '/api/board/query';
export const boardActivityPath = '/api/board/activity';
export const archiveQueryPath = '/api/archive/query';
export const archiveCountPath = '/api/archive/count';
export const ticketLookupPath = '/api/tickets/lookup';

export const source = 'secondary';
export const sourcePath = '/fixtures/team-tickets';
export const sourceName = 'studio';
export const secondSource = 'secondary-two';
export const secondSourcePath = '/fixtures/other-team-tickets';
export const unavailablePath = '/fixtures/' + 'unavailable-folder-'.repeat(12);
export const longID = 'kon-' + 'long-identifier-'.repeat(12);
export const tail = '\n## Notes\n\nProtected note identity: browser-note-1\n\n## Audit\nDo not edit this tail.\n';
export const stamp = '2026-10-01T10:00:00Z';
export const liveTitle = 'Running fixture with a long title explaining terminal keyboard layout and lifecycle behavior';
export const liveBranch = 'fixture/mobile-terminal-keyboard-layout-and-input-lifecycle-with-long-metadata';
export const liveAgent = 'fixture-agent-with-a-long-descriptive-name';
export const supervisorID = 'abcdef-abcd';

export const activityRead = (name, state = 'ok') => ({
  kind: 'tool', id: name, tool: 'read', input: `/fixtures/src/${name}.go`, time: stamp, result_state: state,
});

export function mixedActivityEvents() {
  return [
    { kind: 'model', model: 'fixture-model', time: '2026-10-01T09:59:50Z' },
    { kind: 'tool', id: 'opening-shell', tool: 'bash', time: '2026-10-01T09:59:52Z', result_state: 'ok',
      input: `LC_ALL=C git diff --stat && printf '%s' 'left && middle || end; still quoted' || echo "$(printf nested; printf shell)"; echo done` },
    { kind: 'text', text: 'Checking files before running `go test < ./seed`.', time: stamp },
    ...['main', 'config', 'server'].map(name => activityRead(name)),
    { ...activityRead('missing', 'error'), result: 'File does not exist.' },
    { kind: 'text', text: 'The missing file is optional.', time: '2026-10-01T10:00:45Z' },
    { kind: 'tool', id: 'shell', tool: 'bash', time: '2026-10-01T10:00:45Z', input: 'go test ./...\n# ' + 'x'.repeat(4080),
      input_truncated: true, result_state: 'ok', result: 'PASS\n', truncated: true, summary: '300 lines of output' },
    { kind: 'tool', id: 'legacy', tool: 'write', time: '2026-10-01T10:00:49Z',
      arg: ' /fixtures/old.txt', result: 'Recorded by an older parser.' },
    { ...activityRead('image', 'unknown'), time: '2026-10-01T10:00:52Z' },
    { kind: 'tool', id: 'edit', tool: 'edit', time: '2026-10-01T10:00:58Z', input: '/fixtures/src/optional.go' },
  ];
}

const themeModes = new Set(['system', 'light', 'dark']);

function resolvedProjectPath(path, home) {
  if (!path) return '';
  return posix.normalize(path.startsWith('~/') ? home + path.slice(1) : path).replace(/(.+)\/$/, '$1');
}

function appliedProjects(raw, home) {
  const projects = raw.projects || {};
  return Object.keys(projects).sort().map(name => {
    const project = projects[name];
    return { name, path: project.path, resolved_path: resolvedProjectPath(project.path, home),
      pipeline: project.pipeline ?? '', epic_child_pipeline: project.epic_child_pipeline ?? '', agent: project.agent ?? '',
      ...(project.branch_prefix ? { branch_prefix: project.branch_prefix } : {}),
      ...(project.notify != null ? { notify: project.notify } : {}),
      ...(project.notify_channels?.length ? { notify_channels: project.notify_channels } : {}) };
  });
}

export const withInsets = ({ top = 0, right = 0, bottom = 0, left = 0 }) => page =>
  page.route(/\/app\.css\?v=[0-9a-f]+$/, async route => {
    const response = await route.fetch();
    const body = (await response.text()).replace(/env\(safe-area-inset-(top|right|bottom|left)(?:,[^)]*)?\)/g,
      (_, side) => `${{ top, right, bottom, left }[side]}px`);
    await route.fulfill({ response, body });
  });

export function ticket(id, title, extra = {}) {
  const description = `# ${title}\n\nFixture description.\n\n`;
  return { id, title, status: 'open', kontora: true, source: 'primary',
    path: '/fixtures/repository-with-a-long-name', pipeline: 'standard', agent: 'fixture-agent',
    stages: ['plan', 'code'], stage: 'plan', created_at: stamp, updated_at: stamp,
    history: [], dependencies: [], children: [], links: [],
    description, description_tail: tail, body: description + tail,
    can_edit: true, can_control: true, ...extra };
}

// Settings use a separate raw document from /api/config: draft definitions must
// not silently come from the operational cache. No fixture URL is contacted.
export const settingsRaw = `# Browser settings fixture: preserve comments and aliases.
tickets_dir: /fixtures/primary
worktrees_dir: /fixtures/worktrees
logs_dir: /fixtures/logs
branch_prefix: fixture
auto_pick_up: false
max_concurrent_agents: 3
max_concurrent_epic_supervisors: 9007199254740993
default_agent: fixture-agent
environment: &shared_environment
  FIXTURE_MODE: never-search-environment-value
agents:
  fixture-agent:
    binary: pi
    args: [--model, fixture-model]
    environment: *shared_environment
  draft-only:
    binary: claude
  unsupported:
    binary: custom-runner
  a/b:
    binary: pi
  a_2Fb:
    binary: claude
  ' spaced agent ':
    binary: pi
stages:
  plan:
    prompt: never-search-stage-prompt
    timeout: 30m
  code:
    prompt: Implement the fixture.
    timeout: 1h30m
    model:
      pi: fixture-model
pipelines:
  standard:
    - stage: plan
      agent: fixture-agent
      on_success: next
      on_failure: paused
    - stage: code
      agent: draft-only
      on_success: done
      on_failure: paused
projects:
  Fixture repository:
    path: /fixtures/repository-with-a-long-name
    pipeline: standard
    agent: fixture-agent
    branch_prefix: fixture
    notify_channels: [hook]
web:
  host: 127.0.0.1
  port: 8080
  token: never-search-web-token
assistant:
  agent: fixture-agent
  model: fixture-chat-model
  timeout: 10m
  autonomy: ask
  prompt: never-search-assistant-prompt
  companion:
    enabled: true
    name: Fixture companion
plannotator:
  binary: plannotator
  timeout: 30m
  reviews_dir: /fixtures/reviews
notifications:
  enabled: true
  timeout: 10s
  attempts: 3
  backoff: 5s
  default: [hook]
  channels:
    hook:
      type: webhook
      url: https://fixture.invalid/hook
      method: POST
      headers:
        X-Fixture: never-search-header-value
    telegram:
      type: telegram
      chat_id: '-1001234567890'
      secret_env: FIXTURE_BOT_TOKEN
statuses: [needs_review]
`;

// A small stand-in for the daemon's template preview. It renders the same
// references and binds the token to the whole request and the config revision.
export function templatePreview(config, body) {
  const template = (config.templates || []).find(item => item.id === body.template);
  if (!template) return { error: `unknown template "${body.template}"` };
  const inputs = body.inputs || {};
  const checkout = Object.values(inputs).find(value => value && typeof value === 'object' && !value.sha256 && !value.head_repo);
  const prLink = checkout && !checkout.base_sha ? /\/([^/]+\/[^/]+)\/pull\/(\d+)/.exec(checkout.url || '') : null;
  const pr = prLink && { url: checkout.url, repo: prLink[1], number: prLink[2], head: checkout.expected_branch, branch: checkout.expected_branch,
    base: checkout.base, sha: checkout.head };
  const render = pattern => (pattern || '').replace(/{{\s*inputs\.([\w-]+)(?:\.([\w-]+))?\s*}}/g, (_, id, ref) => {
    const value = inputs[id];
    if (value == null) return '';
    if (typeof value !== 'object') return ref ? '' : String(value);
    return String((value.base_sha || value.sha256 ? value : pr)?.[ref] ?? '');
  });
  const pipeline = template.pipeline;
  const status = body.status || 'open';
  const path = pr ? checkout.expected_path : checkout?.base_sha ? checkout.path : body.path || '';
  if (!path) return { error: 'path is required when the ticket has no pull request or branch input' };
  const workflow = (config.pipeline_infos || []).find(info => info.name === pipeline);
  const warnings = [];
  if (status === 'todo' && workflow?.pushes) {
    warnings.push('Queued tickets can start within seconds. ' + (pr ? `${pipeline} pushes to ${pr.head} on ${pr.repo}#${pr.number} without asking again.`
      : checkout?.base_sha ? `${pipeline} can push ${checkout.branch} to origin without asking again.` : `${pipeline} can push changes without asking again.`));
  }
  const preview = { template: template.id, title: render(template.title), body: render(template.body), pipeline, status, path,
    branch: pr?.head || checkout?.branch || '', base_branch: pr?.base || checkout?.base || '', host: 'fixture-host', instance: config.instance_name,
    board: config.tickets_dir, config_revision: config.revision, inputs, pushes: !!workflow?.pushes, warnings, blockers: [] };
  preview.preview_token = 'fixture:' + JSON.stringify([config.revision, body]);
  return preview;
}

export function deferred() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return { promise, resolve };
}

export function detailPath(folder, id) {
  if (folder === 'primary' && id === 'archived') return '/api/ticket/archived';
  const group = folder.startsWith('server-') ? 'servers' : 'sources';
  return (folder === 'primary' ? '/api' : `/api/${group}/${encodeURIComponent(folder)}`) + `/tickets/${encodeURIComponent(id)}`;
}

export function boardActivityFixture(records, config = {}, sources = []) {
  const status_counts = { in_progress: 0, todo: 0, paused: 0, done: 0, needsInput: 0 };
  const agent_running = Object.create(null);
  const statuses = new Set(['open', 'todo', 'in_progress', 'paused', 'human_review', 'done', 'cancelled', ...(config.custom_statuses || [])]);
  const servers = new Set(sources.filter(s => s.kind === 'server' && s.available).map(s => s.id));
  let global_needs_input = 0, running_agents = 0;
  for (const t of records.values()) {
    const local = !t.source || t.source === 'primary';
    if ((!local && !servers.has(t.source)) || !t.kontora || (t.kind === 'epic' && t.epic_execution !== 'agent')) continue;
    const running = t.execution_active ?? (t.status === 'in_progress');
    if (!running && (!statuses.has(t.status) || isArchived(t))) continue;
    if (running) {
      status_counts.in_progress++;
      if (local) running_agents++;
      if (local && t.agent) agent_running[t.agent] = (agent_running[t.agent] || 0) + 1;
    } else if (['todo', 'paused', 'done'].includes(t.status)) status_counts[t.status]++;
    if (t.waiting_for_input) {
      status_counts.needsInput++;
      if (running) global_needs_input++;
    }
  }
  return { status_counts, agent_running, global_needs_input, running_agents };
}

export function editRevision(record) {
  const fields = ['source', 'id', 'description', 'pipeline', 'path', 'agent', 'branch', 'base_branch'];
  return createHash('sha256').update(JSON.stringify(fields.map(field => record[field] ?? ''))).digest('hex');
}

function listProjection(record) {
  const result = structuredClone(record);
  for (const field of ['body', 'description', 'description_tail', 'history', 'notes', 'last_error', 'last_log', 'summary', 'final_summary', 'review_revision', 'run_preview']) delete result[field];
  if (record.source !== 'primary') {
    for (const field of ['blocks', 'children']) delete result[field];
  }
  return result;
}

// Deterministic populated windows; range names and fields match stats.Result.
// Opt in to avoid multiplying the existing empty-chart browser matrix.
export function populatedStats(range = '90d') {
  const count = { '1d': 1, '1w': 7, '30d': 35, '90d': 98, all: 182 }[range];
  assert.ok(count, `Unknown Stats fixture range: ${range}`);
  const end = Date.UTC(2026, 10, 18), dayMS = 86400000;
  const date = time => new Date(time).toISOString().slice(0, 10);
  const start = end - (count - 1) * dayMS;
  const days = Array.from({ length: count }, (_, i) => ({ date: date(start + i * dayMS), runs: count === 1 ? 120 : (i % 5 + 2) * 4 }));
  const unit = count === 1 ? 'hour' : count <= 7 ? 'day' : 'week';
  const bucketCount = unit === 'hour' ? 24 : unit === 'day' ? count : Math.ceil((count + (new Date(start).getUTCDay() + 6) % 7) / 7);
  const bucketStart = unit === 'week' ? start - ((new Date(start).getUTCDay() + 6) % 7) * dayMS : start;
  const buckets = Array.from({ length: bucketCount }, (_, i) => ({
    start: unit === 'hour' ? `${date(end)}T${String(i).padStart(2, '0')}:00` : date(bucketStart + i * dayMS * (unit === 'week' ? 7 : 1)),
    done: i % 4 + 1, cancelled: i % 3 === 0 ? 1 : 0,
    tokens_in: (i + 1) * 1000, tokens_out: (i + 1) * 100,
    tokens_cache_create: (i + 1) * 100, tokens_cache_read: (i + 1) * 200,
  }));
  const sum = key => buckets.reduce((n, b) => n + b[key], 0);
  const runs = days.reduce((n, d) => n + d.runs, 0), tokens = sum('tokens_in') + sum('tokens_out');
  const busiest = days.reduce((best, day) => day.runs >= best.runs ? day : best);
  return { window: { days: count, unit, buckets: buckets.length, from: date(start), to: date(end) }, days, buckets,
    totals: { shipped: sum('done'), shipped_this_week: 4, runs, median_cycle_ms: 3600000, median_cycle_delta_ms: -60000,
      first_pass_pct: 75, first_pass_visits: 3, tokens_in: sum('tokens_in'), tokens_out: sum('tokens_out'),
      tokens_cache_create: sum('tokens_cache_create'), tokens_cache_read: sum('tokens_cache_read'), tokens_delta_pct: 12,
      busiest_day: busiest.date, busiest_day_runs: busiest.runs },
    live: { running: 1, slots: 3, queued: 2, oldest_wait_ms: 60000, in_review: 1, busy: ['fixture-agent'] },
    stages: [{ name: 'plan', p50_ms: 60000, p90_ms: 120000, share: 25, runs: 1, complete: 1, failed: 0, unknown: 0,
      waiting: 0, blocked: 0, protocol_error: 0, runner_failed: 0, retry_pct: 0, tokens: tokens / 4, tokens_p90: tokens / 4, token_share: 25, token_runs: 1 },
    { name: 'code', p50_ms: 180000, p90_ms: 240000, share: 75, runs: runs - 1, complete: runs - 2, failed: 1, unknown: 0,
      waiting: 0, blocked: 0, protocol_error: 0, runner_failed: 1, retry_pct: 25, tokens: tokens * 3 / 4, tokens_p90: tokens / 2, token_share: 75, token_runs: runs - 1 }],
    agents: [{ name: 'fixture-agent', model: 'fixture-model', runs, first_pass_pct: 75, first_pass_visits: 3,
      median_ms: 120000, tokens_per_run: Math.round(tokens / runs), retries_per_ticket: 0.25 }],
    projects: [{ name: 'Fixture repository', done: sum('done'), median_cycle_ms: 3600000 }] };
}

export function populatedToday(project = '') {
  const start = '2026-12-09T00:00:00Z';
  const hours = Array.from({ length: 24 }, (_, hour) => {
    const label = String(hour).padStart(2, '0') + ':00';
    return { start: `2026-12-09T${label}:00Z`, label, working: hour >= 9 && hour < 16 ? [0.6, 2.4, 3.2, 1.8][hour % 4] : 0,
      waiting: hour === 15 ? 0.4 : 0, scheduled: hour === 18 || hour === 22 };
  });
  return { start, end: '2026-12-10T00:00:00Z', updated_at: '2026-12-09T16:08:00Z',
    shipped: project ? 2 : 4, unmerged: 2, questions: 1, review: 2, blocked: 1, running: 2, slots: 4, queued: 1,
    oldest_waiting: '2026-12-09T14:00:00Z', failed_runs: 1, failed_automations: 0, scheduled_tickets: 1,
    scheduled_automations: 1, stage_runs: 23, automation_runs: 4, automations_available: true, hours,
    projects: [{ name: project || 'kontora', shipped: 2, waiting: 1, running: 2 }], briefing_enabled: true,
    spend: { shipped: { micro_usd: 3280000, tokens: 1300000, priced: 10 }, other: { micro_usd: 1810000, tokens: 700000, priced: 8 },
      automations: { micro_usd: 1060000, tokens: 400000, priced: 4 } } };
}

const rewrittenToday = { headline: 'Four tickets shipped today.', lede: 'Review the four tickets that need attention before starting more work.',
  sections: ['Four tickets finished, and two are unmerged.', 'One question, two reviews and one blocked ticket need attention.',
    'Two tickets are running and one is queued.', 'One stage run failed.', 'One ticket and one automation run are scheduled.'],
  written_at: '2026-12-09T16:07:00Z' };

const pocketIDStart = '/auth/pocket-id/start';
const pocketIDLogout = '/auth/pocket-id/logout';

// Playwright cannot fulfill redirects on WebKit. Serve real auth redirects on
// loopback, with the origin and document policy that the board actually sees.
// This models the browser contract, not the issuer, cookies or OIDC flow.
export async function servePocketIDFixture(environment, { signedIn = false } = {}) {
  const pocketID = { signedIn, logoutStatus: 204, requests: [], rejectedAPI: [] };
  let base;
  const server = createServer(async (req, res) => {
    try {
      const url = new URL(req.url, base);
      assert.equal(url.origin, base);
      if (url.pathname === pocketIDStart || url.pathname === pocketIDLogout) {
        assert.equal(url.search, '', 'Pocket ID routes do not take a token or return URL');
        const { method, headers: { origin } } = req;
        pocketID.requests.push({ method, path: url.pathname, origin });
        if (url.pathname === pocketIDStart && method === 'GET') {
          pocketID.signedIn = true;
          res.writeHead(303, { Location: '/', 'Cache-Control': 'no-store' });
        } else if (url.pathname === pocketIDLogout && method === 'POST' && origin === base) {
          if (pocketID.logoutStatus === 204) pocketID.signedIn = false;
          res.writeHead(pocketID.logoutStatus, { 'Cache-Control': 'no-store' });
        } else res.writeHead(403);
        return res.end();
      }
      assert.equal(req.method, 'GET');
      assert.ok(environment.assets.has(url.pathname) && (!url.search || /^\?v=[0-9a-f]+$/.test(url.search)), `Unknown asset: ${url}`);
      const asset = await fetch(environment.base + url.pathname + url.search, { redirect: 'error' });
      const headers = Object.fromEntries(asset.headers);
      delete headers['content-encoding'];
      delete headers['content-length'];
      res.writeHead(asset.status, headers);
      res.end(Buffer.from(await asset.arrayBuffer()));
    } catch (error) {
      if (!res.headersSent) res.writeHead(500);
      res.end(String(error));
    }
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  base = `http://127.0.0.1:${server.address().port}`;
  return { environment: { ...environment, base }, pocketID, close: () => new Promise(resolve => {
    server.close(resolve); server.closeAllConnections();
  }) };
}

export function fixtures({ base, assets, engine }, options = {}) {
  const { pocketID } = options;
  const authHeaders = pocketID ? { 'X-Kontora-Auth-Mode': 'pocket-id' } : {};
  const todayBriefings = new Map();
  // Keys include source and id so a primary PUT cannot save a secondary namesake.
  const records = new Map();
  const assistantThreads = new Map((options.assistantThreads || []).map(thread => [thread.id, structuredClone(thread)]));
  const botDetails = new Map((options.botDetails || []).map(detail => [detail.profile.id, structuredClone(detail)]));
  const botChats = new Map(Object.entries(structuredClone(options.botChats || {})));
  const deletedBots = new Set();
  const chatReadState = ({ unread = 0, first_unread, read_through }) => ({ unread, first_unread, read_through });
  const markChatRead = (route, path, chat) => {
    const body = route.request().postDataJSON();
    assert.ok(chat.read_through, 'A read acknowledgement requires an activity cursor');
    assert.deepEqual(body, { read_through: chat.read_through });
    chat.unread = 0;
    delete chat.first_unread;
    mutations.push({ method: 'PATCH', path, body });
    return route.fulfill({ status: 204 });
  };
  const botChat = id => botChats.get(id) || { id: `bot-fixture-${id}`, purpose: 'bot', title: botDetails.get(id).profile.name,
    agent: botDetails.get(id).profile.agent, autonomy: 'ask', turns: 0, writes: 0, running: false,
    created_at: stamp, updated_at: stamp, messages: [], events: [], submissions: {} };
  const key = (folder, id) => `${folder}/${id}`;
  const put = t => records.set(key(t.source, t.id), t);
  put(ticket('kon-draft', 'Primary draft', options.ticket));
  put(ticket(longID, 'Long identifier fixture'));
  put(ticket('kon-archived', 'Archived fixture', { status: 'done', archived_at: stamp }));
  put(ticket('kon-draft', 'Secondary namesake', { source, kontora: false,
    can_control: false, can_claim: false, refusal_reason: 'Fixture is edit-only',
    description: 'Secondary-only description.\n', body: 'Secondary-only description.\n' + tail }));
  if (options.secondSecondary) {
    put(ticket('kon-draft', 'Second secondary namesake', { source: secondSource, kontora: false,
      can_control: false, can_claim: false, description: 'Other secondary-only description.\n', body: 'Other secondary-only description.\n' + tail }));
    for (const folder of [source, secondSource]) {
      Object.assign(records.get(key(folder, 'kon-draft')), { summary: 'Shared summary references kon-reference.',
        history: [{ stage: 'code', run: 0, completed_at: stamp, exit_code: 0, summary: 'Shared summary references kon-reference.' }] });
      put(ticket('kon-reference', `${folder} reference target`, { source: folder, kontora: false, can_control: false }));
    }
  }
  put(ticket('kon-live', liveTitle, { status: 'in_progress', stage: 'code', stages: ['plan', 'code', 'test'], started_at: stamp,
    branch: liveBranch, agent: liveAgent, can_edit: false,
    history: [{ stage: 'plan', run: 0, agent: liveAgent, started_at: stamp, completed_at: stamp, exit_code: 0 }] }));
  put(ticket(supervisorID, 'Supervised fixture epic', { kind: 'epic', epic_mode: 'agent', epic_execution: 'agent',
    status: 'in_progress', stage: 'code', started_at: stamp, can_edit: false }));
  put(ticket('kon-done', 'Completed fixture', { status: 'done', stage: 'code', can_edit: false,
    summary: 'Second code run complete.', branch: 'fixture/done', history: [
      { stage: 'code', run: 0, agent: 'fixture-agent', started_at: stamp, completed_at: stamp,
        exit_code: 1, run_outcome: 'failed', summary: 'First code run needs changes.' },
      { stage: 'code', run: 1, agent: 'fixture-agent', started_at: stamp, completed_at: stamp,
        exit_code: 0, run_outcome: 'complete', summary: 'Second code run complete.' },
    ] }));
  put(ticket('kon-epic', 'Passive fixture epic', { kind: 'epic', epic_mode: 'passive' }));
  if (options.onlyRecords) records.clear();
  for (const record of options.records || []) put(record);
  if (options.empty) records.clear();
  const config = { config_path: '/fixtures/config.yaml', home_dir: '/fixtures/home', instance_name: 'mbp', tickets_dir: '/fixtures/primary', theme: options.themePreference ?? 'system', revision: 1, pipelines: ['standard'], default_pipeline: 'standard',
    pipeline_infos: [{ name: 'standard', stages: ['plan', 'code'] }],
    agents: ['fixture-agent'], agent_infos: [{ name: 'fixture-agent', binary: 'pi' }],
    projects: [{ name: 'Fixture repository', path: '/fixtures/repository-with-a-long-name', agent: 'fixture-agent', pipeline: 'standard' }],
    custom_statuses: [], stages: ['plan', 'code'], channels: [], default_channels: [], ...options.config };
  const runPreview = (record, moving = false) => record.run_preview || {
    stages: (record.stages || []).slice(moving ? 0 : Math.max(0, record.stages?.indexOf(record.stage) ?? 0)),
    agent: record.agent, saved_agent: record.agent_override ? record.agent : undefined,
    branch: record.branch || record.auto_branch, repo: record.path,
  };
  const fileUploads = new Map(), attachments = new Map();
  const requests = [], mutations = [], sockets = [], socketRoutes = [], messages = [], terminalInputs = [], violations = [], expectedHTTPFailures = [];
  const descriptionWrites = [], pendingResizes = [], pickupRequests = [], enqueued = [], artifactReads = [];
  const uploads = [], stylesheetRequests = [], authNavigations = [];
  const boardQueries = [], archiveQueries = [], ticketLookups = [], reviewCompletions = [], detailReads = [];
  const rawOutputs = new Map(Object.entries(options.rawOutputs || {
    'kon-done/code/0': 'Recorded occurrence zero: failed code visit.\n',
    'kon-done/code/1': 'Recorded occurrence one: completed code visit.\n',
    'kon-live/code/0': 'Live code registration: unrecorded running output.\n',
  }));
  let mintedNotes = 0, createdThreads = 0;
  const terminalMarkers = new Map(), terminalSnapshotRows = new Map();
  function writeTerminalMarker(url, marker) {
    const index = sockets.findLastIndex(socket => socket.href === url);
    assert.ok(index >= 0, 'The connected socket must be intercepted');
    const ws = socketRoutes[index];
    // A reset for this grid can still be in transit to the browser.
    const rows = terminalSnapshotRows.get(ws);
    terminalMarkers.set(ws, marker);
    ws.send(Buffer.from(`\x1b[2J\x1b[${rows};1H${marker}`));
  }
  const behavior = { createFailure: null, createWait: null, saveFailure: null, outputRevision: 0, activityEvents: null, bracketedPaste: false,
    descriptionWait: null, descriptionFailure: null, editWait: null, holdResizes: false,
    epicWait: null, epicFailure: null, assistantMessageFailure: null, assistantGateWait: null, botLostMessageAck: false,
    changesWait: null, changesFailure: null, lifecycleWait: null, lifecycleFailure: null,
    // Keys are exact request paths. Refusals persist; post-write failures are consumed once.
    lifecycleRefusals: new Map(), lifecyclePostWriteFailures: new Map(), lifecycleAckWait: null,
    reviewTransportFailures: new Map(), // Exact POST paths; one-shot 'before-write' or 'after-write' disconnects.
    noteWait: null, noteDispatchWait: null, noteFailure: null, noteLoseResponse: false,
    assistantCreateWait: null, assistantCreateFailure: null, assistantMissingThreads: new Set(options.assistantMissingThreads || []),
    uploadWait: null, uploadResponse: options.uploadResponse || null, stylesheetFailures: options.stylesheetFailures || 0, rawFailures: new Map(),
    authRequired: options.authRequired || false, authToken: 'fixture-token',
    automationFailure: null, automationReadFailure: null, automationWait: null, automationsAvailable: true, loseCreate: false, loseRun: false,
    unavailableFolder: false, sourcesFailure: false, ticketSources: options.ticketSources,
    boardFailure: null, configFailure: options.configFailure || false,
    whatsNew: options.whatsNew, whatsNewWait: options.whatsNewWait,
    rawConfigUnavailable: options.rawConfigUnavailable || false, rawReadWait: null, configRefreshWait: null,
    saveWait: null, saveResponse: null, conflictOnSave: false, themeWait: null, themeFailure: null,
    assistantConfig: options.assistantConfig || { enabled: true, hint: '', autonomy: 'ask' },
    companionSnapshot: structuredClone(options.companionSnapshot || { enabled: true, name: 'Kotik', health: 'ok', ai_available: false, items: [], revision: 1 }),
    companionWait: options.companionWait || null, companionFailure: null, assistantStopFailure: null };
  let releaseConfig = () => {}, configReads = 0;
  const configWait = options.configRetryPending ? new Promise(resolve => { releaseConfig = resolve; }) : null;
  const fires = ['2026-11-10T08:00:00Z', '2026-11-11T08:00:00Z', '2026-11-12T08:00:00Z', '2026-11-13T08:00:00Z'];
  const runs = Array.from({ length: 29 }, (_, i) => ({ automation_id: 'auto-review', key: 'repository-review', n: 29 - i, revision: 3,
    invocation_id: 'fixture-' + i, phase: 'terminal', outcome: ['complete', 'failed', 'skipped'][i % 3], trigger: i % 2 ? 'manual' : 'schedule',
    scheduled_for: fires[0], accepted_at: fires[0], started_at: fires[0], completed_at: '2026-11-10T08:04:12Z',
    exit_code: i % 3 === 1 ? 1 : 0, result: 'Fixture result for run ' + (29 - i), cost: i % 3 === 2 ? null : '0.31' }));
  const definitions = new Map([['auto-review', { id: 'auto-review', key: 'repository-review', revision: 1,
    name: 'Repository review', project: 'Fixture repository', path: config.projects[0].path, agent: 'fixture-agent', model: 'sonnet', prompt: 'Review recent changes. {{ .Run.Number }}',
    schedule: '0 9 * * 1-5', schedule_human: 'Every weekday at 09:00', timezone: 'Europe/Berlin', workspace: 'worktree', overlap: 'skip', timeout: '30m',
    enabled: false, running: false, created_at: stamp, next: fires[0], next_runs: fires, last_run: runs[0], runs_total: 214, success_rate: 95, avg_wall: 252,
    spend_30d: '12.34', priced_runs: 19, tracked_runs: 20 }]]);
  const botAutomations = id => [...definitions.values()].filter(definition => definition.bot_id === id);
  const botRun = (automation, n, detail) => (detail.runs || []).find(run => run.automation_id === automation && run.n === n);
  const botAnswerSubmission = question => `run-answer:${question.id}`;
  const botTime = at => at ? Date.parse(at) || 0 : 0;
  const botProfiles = () => [...botDetails.values()].map(({ profile, questions = [], runs: history = [], memory = [], receipts = [] }) => {
    const chat = botChat(profile.id), automations = botAutomations(profile.id);
    const ordered = [...history].sort((a, b) => botTime(a.accepted_at) - botTime(b.accepted_at));
    const lastActivity = Math.max(0, botTime(chat.turns && chat.updated_at),
      ...history.flatMap(run => [run.accepted_at, run.started_at, run.completed_at]).map(botTime),
      ...[...memory, ...receipts].map(item => botTime(item.at)));
    return { ...profile, open_questions: questions.filter(question => !question.sent).length, chat_turns: chat.turns,
      unread: chat.unread ?? 0, chat_running: chat.running,
      automation_count: automations.length, last_activity: lastActivity ? new Date(lastActivity).toISOString() : null,
      run_outcomes: ordered.slice(-14).map(run => run.phase === 'terminal' ? run.outcome : 'running'),
      running: chat.running || history.some(run => ['preparing', 'running', 'stopping'].includes(run.phase)) };
  });
  const botSnapshot = detail => {
    const { messages, events, submissions, runs, unread, first_unread, read_through, ...chat } = botChat(detail.profile.id);
    return { runs: [], receipts: [], questions: [], memory: [], ...detail, automations: botAutomations(detail.profile.id),
      chat: { ...chat, latest_message: messages?.at(-1)?.text, latest_reply: events?.findLast(event => event.kind === 'text')?.text } };
  };
  const receipts = new Map(), runReceipts = new Map();
  const specFields = ['agent', 'enabled', 'model', 'name', 'overlap', 'path', 'prompt', 'schedule', 'timeout', 'timezone', 'workspace'];
  const spec = value => {
    const { bot_id, unattended, ...ordinary } = value;
    assert.deepEqual(Object.keys(ordinary).sort(), specFields);
    if (bot_id) assert.ok(botDetails.has(bot_id), 'Automation must name a configured bot');
    if (unattended) assert.ok(bot_id, 'Unattended writes need an attached bot');
  };
  const configWrites = [];
  let rawConfig = options.rawConfig ?? 'tickets_dir: /fixtures/primary\nauto_pick_up: false\nmax_concurrent_agents: 3\nagents:\n  fixture-agent:\n    binary: pi\n';
  const configuredProject = path => path && config.projects.find(project =>
    resolvedProjectPath(project.path, config.home_dir) === resolvedProjectPath(path, config.home_dir));
  const sources = () => {
    const folders = (behavior.ticketSources ?? [
      { id: source, path: sourcePath, name: sourceName, available: true },
      ...(options.secondSecondary ? [{ id: secondSource, path: secondSourcePath, name: 'build-box', available: true }] : []),
      ...(behavior.unavailableFolder ? [{ id: 'unavailable', path: unavailablePath, name: 'frost', available: false, error: 'Fixture folder unavailable' }] : []),
    ]).filter(folder => folder.id !== 'primary');
    return [{ id: 'primary', path: config.tickets_dir, name: config.instance_name, available: true },
      ...folders.map(folder => behavior.sourcesFailure ? { ...folder, available: false, error: 'Sources offline' } : folder)];
  };
  const scoped = scopedQueries({ records, sources, config, projectForPath: configuredProject, projectTicket: listProjection,
    projectName: t => configuredProject(t.path)?.name || posix.basename(t.path || '') });
  const active = record => record.execution_active ?? (record.status === 'in_progress');
  const serverFor = id => sources().find(s => s.id === id && s.kind === 'server' && s.available);
  // Preserve the local fixture keys, but never let a server read a namesake's artifacts.
  const artifactKey = record => record.source === 'primary' ? record.id : key(record.source, record.id);
  const json = (route, value, status = 200) => route.fulfill({ status, headers: authHeaders, contentType: 'application/json', body: JSON.stringify(value) });
  const heldReads = [], readQueues = new Map();
  function chatEventPage(events, offset, limit) {
    const page = { offset, tape: { events: events.slice(offset) } };
    if (limit && offset) {
      for (const event of events.slice(0, offset)) {
        if (event.time && (!page.prior_time || Date.parse(event.time) > Date.parse(page.prior_time))) page.prior_time = event.time;
      }
    }
    return page;
  }
  const reviewOutcome = ({ source, id, title, status, can_control, final_summary, review_revision }) =>
    ({ ...(source !== 'primary' && { source }), id, title, status, can_control, final_summary, review_revision });
  function holdRead(path, { delayBody = false, method = 'GET' } = {}) {
    const started = deferred(), response = deferred(), done = deferred(), body = deferred(), decoding = deferred();
    const held = { path, method, started: started.promise, done: done.promise, decoding: decoding.promise, claimed: false,
      decodeID: delayBody ? String(heldReads.length) : null, body,
      releaseBody: () => body.resolve(), signalDecoding: decoding.resolve,
      release: result => response.resolve(structuredClone(result || {})), response, signalStarted: started.resolve, signalDone: done.resolve };
    if (!delayBody) held.releaseBody();
    heldReads.push(held);
    if (!readQueues.has(path)) readQueues.set(path, []);
    readQueues.get(path).push(held);
    return held;
  }
  const holdSnapshot = () => holdRead(boardQueryPath, { method: 'POST' });
  const holdDetail = (folder, id = 'kon-draft') => holdRead(detailPath(folder, id));
  const pendingSnapshot = options.pendingSnapshot ? holdSnapshot() : null;
  function failBoardRead(route, path) {
    if (!behavior.boardFailure || readQueues.get(path)?.length) return;
    expectedHTTPFailures.push(base + path);
    return json(route, { error: behavior.boardFailure }, 503);
  }
  async function readResponse(route, path, value, contentType = 'application/json') {
    const failureURL = route.request().url?.() || base + path;
    const held = readQueues.get(path)?.shift();
    if (!held) return contentType === 'application/json' ? json(route, value) : route.fulfill({ contentType, headers: authHeaders, body: value });
    const snapshot = structuredClone(value);
    held.claimed = true;
    held.signalStarted();
    try {
      const result = await held.response.promise;
      if (result.failure === 'network') {
        expectedHTTPFailures.push(failureURL);
        return await route.abort('failed');
      }
      if (result.failure === 'http') {
        expectedHTTPFailures.push(failureURL);
        return await json(route, { error: result.error ?? 'Fixture detail read failed' }, 503);
      }
      const headers = { ...authHeaders, ...result.headers, ...(held.decodeID === null ? {} : { 'X-Fixture-Decode': held.decodeID }) };
      if (result.failure === 'json') return await route.fulfill({ contentType: 'application/json', body: '{invalid json', headers });
      const status = result.status || 200;
      if (status >= 400) expectedHTTPFailures.push(failureURL);
      // Playwright's WebKit backend rejects every 3xx status, including 304.
      if (status === 304) headers['X-Fixture-Status'] = '304';
      const payload = result.value ?? snapshot;
      return await route.fulfill({ status: status === 304 ? 200 : status, contentType, headers,
        body: status === 304 || status === 204 ? '' : contentType === 'application/json' ? JSON.stringify(payload) : payload });
    } finally { held.signalDone(); }
  }
  async function releaseReads() {
    for (const held of heldReads) { held.release(); held.releaseBody(); }
    await Promise.all(heldReads.filter(held => held.claimed).map(held => held.done));
  }

  async function api(route, url) {
    const request = route.request(), method = request.method(), path = url.pathname;
    const serverTicket = path.match(/^\/api\/servers\/(server-[^/]+)\/tickets\/([^/]+)(?:\/(changes|logs|activity|review-outcome|review-complete|run))?$/);
    const serverPlugin = path.match(/^\/api\/servers\/(server-[^/]+)\/plugins\/(catalog|view|run|requests\/([a-zA-Z0-9_-]+))$/);
    const openingChanges = method === 'GET' && url.searchParams.get('view') === 'opening' &&
      (serverTicket?.[3] === 'changes' || /^\/api\/tickets\/[^/]+\/changes$/.test(path));
    requests.push(`${method} ${path}${openingChanges ? url.search : ''}`);
    const allowedQuery = options.bootstrap && path === '/api/events' ? ['after', 'startup']
      : /\/reactions(?:\/[^/]+)?$/.test(path) ? ['actor']
      : method === 'GET' && ((serverTicket && !serverTicket[3]) || /^\/api\/tickets?\/[^/]+$/.test(path)) ? ['view']
      : openingChanges ? ['view']
      : options.capturedFiles?.[path] ? ['view', 'generation', 'report_id']
      : path === '/api/stats' ? ['range', 'project', 'pipeline']
      : ['/api/today', '/api/today/briefing'].includes(path) ? ['project']
      : path === '/api/whats-new' ? ['since']
      : path === '/api/plugins/catalog' || serverPlugin?.[2] === 'catalog' ? ['ticket']
      : serverPlugin?.[3] ? ['board']
      : /\/runs$/.test(path) ? ['offset', 'limit']
      : /\/runs\/\d+\/log$/.test(path) ? ['raw']
      : /^\/api\/(?:assistant\/threads\/[^/]+|bots\/[^/]+\/chat)\/activity$/.test(path) ? ['after', 'limit']
      : /\/logs$/.test(path) ? ['stage', 'run', 'stage_only']
      : path === '/api/attachments' ? ['name', 'size', 'sha256', 'media_type']
      : /\/activity$/.test(path) ? ['stage', 'run', 'offset', 'limit', 'before', 'after', 'log_tail_bytes', 'results'] : [];
    assert.ok([...url.searchParams.keys()].every(k => allowedQuery.includes(k)), `Unexpected query: ${url}`);
    if (method === 'GET') {
      assert.ok(!['/api/tickets', '/api/tickets/archived'].includes(path) &&
        !/^\/api\/sources\/[^/]+\/tickets$/.test(path), `Unexpected legacy scope read: ${path}`);
    }
    if (pocketID ? !pocketID.signedIn : behavior.authRequired && ['/api/config', '/api/assistant', '/api/whats-new', '/api/bootstrap', boardQueryPath, boardActivityPath, archiveQueryPath, archiveCountPath, ticketLookupPath].includes(path)) {
      pocketID?.rejectedAPI.push(`${method} ${path}`);
      expectedHTTPFailures.push(url.href);
      return json(route, { error: 'Fixture authentication required' }, 401);
    }
    if (method === 'GET' && options.capturedFiles?.[path]) {
      const { contentType, body } = options.capturedFiles[path];
      return readResponse(route, path, body, contentType);
    }
    if (serverPlugin) {
      const [, owner, operation] = serverPlugin;
      assert.ok(serverFor(owner), `Unknown or offline server: ${path}`);
      const plugins = options.serverPlugins?.[owner];
      if (serverPlugin[3]) {
        assert.equal(method, 'GET');
        return json(route, await plugins.receipt(serverPlugin[3], url.searchParams.get('board')));
      }
      if (operation === 'run') {
        assert.equal(method, 'POST');
        return json(route, await plugins.run(request.postDataJSON()));
      }
      if (operation === 'catalog') {
        assert.equal(method, 'GET');
        return readResponse(route, path, { connected: true, protocol: 1, operations: ['catalog', 'view', 'events'], features: [], packages: [],
          board: owner, revision: 'generation-1', commands: [], views: [], ...plugins?.catalog });
      }
      assert.equal(method, 'POST');
      assert.ok(plugins?.view, `Unexpected server plugin view: ${path}`);
      return readResponse(route, path, await plugins.view(request.postDataJSON()));
    }
    if (method === 'GET' && path === '/api/plugins/catalog') {
      const target = url.searchParams.get('ticket');
      return readResponse(route, path, { board: 'fixture', revision: 'generation-1', commands: [], views: [], forms: [],
        ...options.pluginCatalog, ...(target && { target_revision: 'ticket-' + target }) });
    }
    if (method === 'GET' && path === '/api/plugins/jobs' && options.pluginJobs) {
      return readResponse(route, path, options.pluginJobs());
    }
    const cancelJob = path.match(/^\/api\/plugins\/jobs\/([\w-]+)\/cancel$/);
    if (method === 'POST' && cancelJob && options.pluginCancelJob) {
      assert.deepEqual(request.postDataJSON(), {});
      return readResponse(route, path, options.pluginCancelJob(cancelJob[1]));
    }
    const receipt = path.match(/^\/api\/plugins\/requests\/([\w-]+)$/);
    if (method === 'GET' && receipt && options.pluginRequest) {
      return readResponse(route, path, options.pluginRequest(receipt[1]));
    }
    if (method === 'GET' && path === '/api/plugins/diagnostics' && options.pluginDiagnostics) {
      return readResponse(route, path, options.pluginDiagnostics);
    }
    if (method === 'GET' && path === '/api/plugins/history' && options.pluginHistory) {
      return readResponse(route, path, options.pluginHistory);
    }
    if (method === 'GET' && options.pluginTrace && path === '/api/plugins/traces/' + options.pluginTrace.trace_id) {
      return readResponse(route, path, options.pluginTrace);
    }
    if (method === 'POST' && path === '/api/plugins/view' && options.pluginView) {
      return readResponse(route, path, await options.pluginView(request.postDataJSON()));
    }
    if (method === 'POST' && path === '/api/plugins/run' && options.pluginRun) {
      return readResponse(route, path, await options.pluginRun(request.postDataJSON()));
    }
    if (method === 'POST' && path === '/api/bootstrap') {
      if (pocketID) assert.equal(await request.headerValue('origin'), base);
      const { config_revision, board } = request.postDataJSON();
      assert.equal(config_revision, config.revision);
      boardQueries.push(board);
      const failure = failBoardRead(route, path);
      if (failure) return failure;
      return readResponse(route, path, { config_revision, board: { ...scoped.board(board, options.boardNow), ...boardActivityFixture(records, config, sources()) } });
    }
    if (method === 'POST' && path === boardQueryPath) {
      if (pocketID) assert.equal(await request.headerValue('origin'), base);
      const query = request.postDataJSON();
      boardQueries.push(query);
      const failure = failBoardRead(route, path);
      if (failure) return failure;
      const result = scoped.board(query, options.boardNow);
      if (result.review_ids?.length) {
        const first = records.get(key('primary', result.review_ids[0]));
        if (first) result.first_outcome = reviewOutcome(first);
      }
      if (result.stale) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: 'Board results changed; restart from the first page' }, 409);
      }
      return readResponse(route, path, result);
    }
    if (method === 'GET' && path === boardActivityPath) return readResponse(route, path, boardActivityFixture(records, config, sources()));
    if (method === 'POST' && path === archiveQueryPath) {
      const query = request.postDataJSON();
      archiveQueries.push(query);
      const result = scoped.archive(query);
      if (result.stale) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: 'Archive changed' }, 409);
      }
      return readResponse(route, path, result);
    }
    if (method === 'GET' && path === archiveCountPath) return readResponse(route, path, scoped.archiveCount());
    if (method === 'POST' && path === ticketLookupPath) {
      const query = request.postDataJSON();
      ticketLookups.push(query);
      if (query.mode === 'epic' || (query.mode === 'search' && query.scope === 'epic_candidates')) {
        const epic = records.get(key('primary', query.epic_id));
        if (!epic || epic.kind !== 'epic' || isArchived(epic)) {
          expectedHTTPFailures.push(base + path);
          return json(route, { error: 'Ticket not found' }, 404);
        }
      }
      return readResponse(route, path, scoped.lookup(query));
    }
    if (path === '/api/bots' && method === 'GET') return readResponse(route, path, { available: !!options.botDetails, bots: botProfiles() });
    const botMatch = path.match(/^\/api\/bots\/([^/]+)(.*)$/);
    if (botMatch) {
      const botID = decodeURIComponent(botMatch[1]), suffix = botMatch[2], detail = botDetails.get(botID);
      const failure = (status, error) => {
        expectedHTTPFailures.push(url.href);
        return json(route, { error }, status);
      };
      if (!suffix && method === 'PUT') {
        const body = request.postDataJSON();
        const { create_only, ...profile } = body;
        assert.equal(body.id, botID);
        if (deletedBots.has(botID) || (create_only && detail)) return failure(409, 'That bot ID is already in use or was used before. Pick another.');
        botDetails.set(botID, { ...detail, profile });
        mutations.push({ method, path, body });
        return route.fulfill({ status: 204 });
      }
      if (!detail) return failure(404, 'Bot not found');
      if (!suffix && method === 'GET') return readResponse(route, path, botSnapshot(detail));
      if (!suffix && method === 'DELETE') {
        botDetails.delete(botID);
        botChats.delete(botID);
        deletedBots.add(botID);
        mutations.push({ method, path });
        return route.fulfill({ status: 204 });
      }
      if (suffix === '/memory/undo' && method === 'POST') {
        const body = request.postDataJSON(), memory = detail.memory || [];
        if (body.expected !== Math.max(0, ...memory.map(item => item.revision))) return failure(409, 'Memory revision changed');
        const text = body.revision ? memory.find(item => item.revision === body.revision)?.text : '';
        assert.ok(text !== undefined, 'Undo must target a recorded revision');
        detail.memory = [...memory, { revision: body.expected + 1, text, source: {}, at: stamp }];
        mutations.push({ method, path, body });
        return route.fulfill({ status: 204 });
      }
      const followup = suffix.match(/^\/runs\/([^/]+)\/(\d+)\/followup$/);
      if (followup && method === 'POST') {
        const automation_id = decodeURIComponent(followup[1]), n = Number(followup[2]), body = request.postDataJSON();
        if (!botRun(automation_id, n, detail)?.followup_available) return failure(404, 'Run not recorded');
        const context = { automation_id, run: n };
        const draft = { text: 'What did this run find, and what should we do next?', context };
        if (body.answer?.trim()) {
          const question = detail.questions?.find(q => q.automation_id === automation_id && q.run === n);
          if (!question) return failure(404, 'Question not found');
          if (question.answer && question.answer !== body.answer.trim()) return failure(409, 'This question already has a saved answer');
          question.answer = draft.text = body.answer.trim();
          draft.question = question.id;
          draft.submission_id = botAnswerSubmission(question);
        }
        mutations.push({ method, path, body });
        return json(route, draft);
      }
      const chatMatch = suffix.match(/^\/chat(?:\/(activity|stream|stop|messages|read))?$/);
      if (chatMatch) {
        const chat = botChat(botID), action = chatMatch[1];
        const { events, submissions, runs, unread, first_unread, read_through, ...info } = chat;
        if (!action && method === 'GET') return readResponse(route, path, info);
        if (action === 'activity' && method === 'GET') {
          const after = url.searchParams.get('after');
          assert.ok(after !== null && /^\d+$/.test(after), 'Bot chat activity requires a numeric cursor');
          const limit = url.searchParams.get('limit');
          if (limit === '0') return readResponse(route, path, { running: chat.running, gate: chat.gate });
          const offset = limit ? Math.max(0, (events?.length || 0) - Number(limit)) : Math.min(Number(after), events?.length ?? 0);
          return readResponse(route, path, { messages: chat.messages, running: chat.running, autonomy: chat.autonomy,
            ...chatEventPage(events || [], offset, limit), submissions: submissions || {}, runs, ...chatReadState(chat) });
        }
        if (action === 'read' && method === 'PATCH') return markChatRead(route, path, chat);
        if (action === 'stream' && method === 'GET') return route.fulfill({ contentType: 'text/event-stream', body: chat.running
          ? 'retry: 3600000\n\nevent: reset\ndata: {"gen":1,"text":"An explanation is still running."}\n\n'
          : 'event: done\ndata: {}\n\n' });
        if (action === 'messages' && method === 'POST') {
          const body = request.postDataJSON();
          const { text, autonomy, submission_id, context, question: questionID, ...extra } = body;
          assert.deepEqual(extra, {});
          assert.ok(text?.trim());
          assert.ok(typeof submission_id === 'string' && submission_id);
          if (autonomy !== undefined) assert.ok(['read', 'ask', 'auto'].includes(autonomy));
          if (context !== undefined) {
            assert.deepEqual(Object.keys(context).sort(), ['automation_id', 'run']);
            assert.ok(botRun(context.automation_id, context.run, detail)?.followup_available, 'Chat context must name a recorded run');
          }
          const question = questionID === undefined ? null : detail.questions?.find(q => q.id === questionID);
          if (questionID !== undefined) {
            assert.ok(question?.answer, 'A question submission must refer to a saved answer');
            assert.deepEqual(context, { automation_id: question.automation_id, run: question.run });
            assert.equal(text, question.answer);
            assert.equal(submission_id, botAnswerSubmission(question));
          }
          mutations.push({ method, path, body });
          if (behavior.assistantMessageFailure) return failure(503, behavior.assistantMessageFailure);
          if (Object.hasOwn(submissions || {}, submission_id)) return route.fulfill({ status: 202 });
          const n = ++chat.turns;
          const at = new Date(Math.max(Date.parse(chat.messages.at(-1)?.at ?? stamp), Date.parse(stamp)) + 60_000).toISOString();
          const replyAt = new Date(Date.parse(at) + 1_000).toISOString();
          chat.autonomy = autonomy ?? chat.autonomy;
          chat.updated_at = replyAt;
          chat.messages.push({ n, text, at, ...(context && { context: { ...context, ...(question && { question: question.id }) } }) });
          (chat.events ||= []).push({ kind: 'text', time: replyAt, text: `Recorded reply to turn ${n}.` });
          (chat.submissions ||= {})[submission_id] = n;
          if (question) Object.assign(question, { sent: true, turn: n });
          botChats.set(botID, chat);
          if (behavior.botLostMessageAck) {
            behavior.botLostMessageAck = false;
            return failure(503, 'Bot message response lost after admission');
          }
          return route.fulfill({ status: 202 });
        }
        if (action === 'stop' && method === 'POST') {
          assert.ok(chat.running, 'Stop must target a running bot chat');
          assert.equal(request.postData(), null);
          chat.running = false;
          mutations.push({ method, path });
          return route.fulfill({ status: 204 });
        }
      }
    }
    if (path === '/api/automations' && method === 'GET') return json(route, { available: behavior.automationsAvailable,
      error: behavior.automationsAvailable ? undefined : 'Automation store locked', definitions: [...definitions.values()] });
    if (path === '/api/automations/preview' && method === 'POST') {
      const schedule = request.postDataJSON();
      assert.deepEqual(Object.keys(schedule).sort(), ['schedule', 'timezone']);
      assert.equal(typeof schedule.schedule, 'string'); assert.ok(schedule.timezone);
      if (schedule.timezone === 'Invalid/Zone') {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: 'Invalid timezone' }, 400);
      }
      // Explicit authoritative parser cases, not a permissive catch-all. Unknown
      // inputs still fail strict interception rather than silently validating.
      const rejected = new Map([
        ['0 9 * *', 'cron takes 5 fields'],
        ['61 9 * * *', 'minute out of range'],
        ['0 9 31 2 *', 'schedule has no occurrences'],
        ['not a schedule', 'invalid schedule'],
      ]);
      if (rejected.has(schedule.schedule)) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: rejected.get(schedule.schedule) }, 400);
      }
      assert.ok(new Set(['0 9 * * 1-5', '0 * * * *', '0 */6 * * *', '0 9 * * *',
        '0 3 * * *', '0 10 * * 1', '30m', '1.5h', '0.5h']).has(schedule.schedule),
      `Unmodelled authoritative preview schedule: ${schedule.schedule}`);
      return json(route, { occurrences: fires, human: schedule.schedule === '1.5h' ? 'Every 1h30m' : 'Every weekday at 09:00' });
    }
    if (path === '/api/automations' && method === 'POST') {
      if (behavior.automationWait) await behavior.automationWait;
      if (behavior.automationFailure) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: behavior.automationFailure.error }, behavior.automationFailure.status);
      }
      const body = request.postDataJSON();
      assert.deepEqual(Object.keys(body).sort(), ['definition', 'key', 'request_id']);
      assert.ok(body.request_id && body.key); spec(body.definition);
      if (receipts.has(body.request_id)) return json(route, receipts.get(body.request_id));
      const definition = { ...body.definition, key: body.key, id: 'auto-created-' + receipts.size, revision: 1, running: false, created_at: stamp,
        next: fires[0], next_runs: fires, schedule_human: 'Every weekday at 09:00', runs_total: 0, success_rate: null, avg_wall: null, spend_30d: null };
      definitions.set(definition.id, definition); receipts.set(body.request_id, structuredClone(definition));
      mutations.push({ method, path, body });
      if (behavior.loseCreate) { behavior.loseCreate = false; expectedHTTPFailures.push(base + path); return json(route, { error: 'Create response lost after commit' }, 503); }
      return json(route, definition, 201);
    }
    const automationMatch = path.match(/^\/api\/automations\/([^/]+)(?:\/(run|stop|pause|resume|runs)(?:\/(\d+)\/(log|terminal))?)?$/);
    if (automationMatch) {
      const [, id, action, occurrence, output] = automationMatch;
      const definition = definitions.get(id);
      // A deleted automation can still have a retained run log.
      const retained = !definition && method === 'GET' && output === 'log' &&
        [...botDetails.values()].map(detail => botRun(id, Number(occurrence), detail)).find(Boolean);
      if (!definition && !retained) { expectedHTTPFailures.push(base + path); return json(route, { error: 'Automation not found' }, 404); }
      if (method === 'GET' && action === 'runs') {
        const history = retained ? [retained] : runs.filter(run => run.automation_id === id);
        if (automationMatch[3]) {
          const n = Number(automationMatch[3]); assert.ok(history.some(run => run.n === n));
          if (automationMatch[4] === 'terminal') {
            assert.ok(definition.running && definition.current_run.n === n);
            return json(route, { session: 'fixture-automation-session', window: '@7', identity: { window_id: '@7', session_id: '$3' } });
          }
          const lines = [{ at: fires[0], source: 'kontora', kind: 'lifecycle', text: `automation ${id} · run #${n} · trigger schedule` },
            { at: fires[0], source: 'agent', kind: 'tool_call', text: 'Inspect repository' },
            { at: fires[0], source: 'agent', kind: 'success', text: 'No regressions <script>not markup</script>' }];
          const raw = lines.map(line => line.text).join('\n') + '\n';
          if (url.searchParams.get('raw') === '1') return route.fulfill({ contentType: 'text/plain; charset=utf-8', body: raw });
          return json(route, { lines, raw });
        }
        const offset = Number(url.searchParams.get('offset')), limit = Number(url.searchParams.get('limit'));
        assert.ok(limit >= 20 && limit <= 100); return json(route, { runs: history.slice(offset, offset + limit), total: history.length });
      }
      if (method === 'GET' && !action) {
        if (behavior.automationReadFailure) {
          expectedHTTPFailures.push(base + path);
          return json(route, { error: behavior.automationReadFailure }, 500);
        }
        return json(route, definition);
      }
      const body = request.postDataJSON();
      mutations.push({ method, path, body });
      if (method === 'POST' && action === 'run') {
        assert.deepEqual(Object.keys(body), ['request_id']); assert.ok(body.request_id);
        const key = definition.id + ':' + body.request_id;
        if (!runReceipts.has(key)) {
          const run = { automation_id: definition.id, key: definition.key, n: Math.max(0, ...runs.filter(run => run.automation_id === definition.id).map(run => run.n)) + 1,
            revision: 1, invocation_id: body.request_id, phase: definition.running && definition.overlap === 'skip' ? 'terminal' : definition.running && definition.overlap === 'queue' ? 'queued' : 'running',
            outcome: definition.running && definition.overlap === 'skip' ? 'skipped' : '', trigger: 'manual', accepted_at: fires[0], started_at: fires[0] };
          runs.unshift(run); runReceipts.set(key, run);
          if (run.phase === 'running') definitions.set(definition.id, { ...definition, running: true, current_run: run, runs_total: (definition.runs_total || 0) + 1 });
        }
        if (behavior.loseRun) { behavior.loseRun = false; expectedHTTPFailures.push(base + path); return json(route, { error: 'Run response lost after allocation' }, 503); }
        return json(route, runReceipts.get(key), 202);
      }
      if (method === 'POST' && action === 'stop') {
        assert.deepEqual(body, { n: definition.current_run.n });
        const stopped = { ...definition.current_run, phase: 'terminal', outcome: 'failed', exit_code: 143, completed_at: '2026-11-10T08:04:12Z', result: 'stopped by user' };
        runs.splice(runs.findIndex(run => run.automation_id === definition.id && run.n === body.n), 1, stopped);
        definitions.set(definition.id, { ...definition, running: false, current_run: null, last_run: stopped }); return json(route, stopped, 202);
      }
      if (behavior.automationWait) await behavior.automationWait;
      if (behavior.automationFailure) { expectedHTTPFailures.push(base + path); return json(route, { error: behavior.automationFailure.error }, behavior.automationFailure.status); }
      if (body.revision !== definition.revision) { expectedHTTPFailures.push(base + path); return json(route, { error: 'Revision conflict' }, 409); }
      if (method === 'DELETE' && !action) { assert.deepEqual(Object.keys(body), ['revision']); definitions.delete(definition.id); return route.fulfill({ status: 204 }); }
      if (method === 'POST' && ['pause', 'resume'].includes(action)) {
        assert.deepEqual(Object.keys(body), ['revision']); const saved = { ...definition, enabled: action === 'resume', revision: definition.revision + 1 };
        definitions.set(saved.id, saved); return json(route, saved);
      }
      assert.equal(method, 'PUT'); assert.equal(action, undefined); assert.deepEqual(Object.keys(body).sort(), ['definition', 'revision']); spec(body.definition);
      const saved = { ...definition, ...body.definition, revision: definition.revision + 1 };
      if (!body.definition.bot_id) delete saved.bot_id;
      if (!body.definition.unattended || saved.bot_id !== definition.bot_id) delete saved.unattended;
      definitions.set(saved.id, saved); return json(route, saved);
    }
    if (method === 'GET') {
      switch (path) {
        case '/api/config':
          if (behavior.configFailure || (options.configRetryPending && ++configReads === 1)) {
            expectedHTTPFailures.push(base + path);
            return json(route, { error: 'Configuration temporarily unavailable' }, 503);
          }
          if (configWait) await configWait;
          if (behavior.configRefreshWait) await behavior.configRefreshWait;
          if (options.bootstrap) return route.fulfill({ contentType: 'application/json', body: JSON.stringify(config),
            headers: { ...authHeaders, 'X-Kontora-Event-Cursor': 'fixture.42' } });
          return readResponse(route, path, config);
        // Selected secondary details still refresh folder health independently;
        // board views receive the same catalog as part of the scoped reply.
        case '/api/ticket-sources': return json(route, sources());
        case '/api/whats-new': {
          if (behavior.whatsNewWait) await behavior.whatsNewWait;
          const since = url.searchParams.get('since');
          const update = behavior.whatsNew;
          if (!update || since === update.version) return json(route, {});
          return json(route, since ? update : { version: update.version });
        }
        case '/api/assistant': return readResponse(route, path, behavior.assistantConfig);
        case '/api/assistant/threads': return json(route, { threads: [...assistantThreads.values()].map(({ messages, events, gate, first_unread, read_through, unread = 0, ...thread }) => ({ ...thread, unread })) });
        case '/api/assistant/companion':
          if (behavior.companionWait) await behavior.companionWait;
          if (behavior.companionFailure) {
            expectedHTTPFailures.push(base + path);
            return json(route, { error: behavior.companionFailure }, 503);
          }
          return json(route, behavior.companionSnapshot);
        case '/api/events': return route.fulfill({ headers: authHeaders, contentType: 'text/event-stream', body: 'retry: 3600000\n\n: offline fixture\n\n' });
        case '/api/config/raw':
          if (behavior.rawReadWait) await behavior.rawReadWait;
          if (behavior.rawConfigUnavailable) {
            expectedHTTPFailures.push(base + path);
            return json(route, { error: 'No config file' }, 501);
          }
          return json(route, { content: rawConfig });
        case '/api/today': {
          const project = url.searchParams.get('project') || '';
          const data = populatedToday(project);
          data.briefing = todayBriefings.get(project) || (options.todayBriefing && !project ? rewrittenToday : undefined);
          return readResponse(route, path, data);
        }
        case '/api/stats': {
          const stats = options.populatedStats ? populatedStats(url.searchParams.get('range') || '90d')
            : { totals: { done: 1, runs: 2, first_pass_pct: 50 }, live: {}, days: [], buckets: [], stages: [], agents: [], projects: [] };
          const project = url.searchParams.get('project');
          if (project) stats.project_matched = [...records.values()].some(t => t.source === 'primary' && t.path &&
            (configuredProject(t.path)?.name || posix.basename(t.path)) === project);
          return readResponse(route, path, stats);
        }
      }
    }
    if (method === 'POST' && path === '/api/today/briefing') {
      const project = url.searchParams.get('project') || '';
      mutations.push({ method, path, project });
      await behavior.todayRewriteWait;
      todayBriefings.set(project, rewrittenToday);
      return json(route, rewrittenToday);
    }
    if (method === 'PUT' && path === '/api/config/theme') {
      assert.match(request.headers()['content-type'] || '', /^application\/json(?:;|$)/i);
      const body = request.postDataJSON();
      assert.deepEqual(Object.keys(body), ['theme']);
      assert.ok(themeModes.has(body.theme), `Unexpected theme preference: ${body.theme}`);
      mutations.push({ method, path, body });
      if (behavior.themeWait) await behavior.themeWait;
      const failure = behavior.themeFailure;
      if ((!failure || failure.written) && !behavior.rawConfigUnavailable) {
        const doc = yaml.parseDocument(rawConfig);
        if (!doc.get('web')) doc.set('web', doc.createNode({}));
        doc.setIn(['web', 'theme'], body.theme);
        rawConfig = String(doc);
      }
      if (failure) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: failure.error, code: failure.code }, failure.status);
      }
      config.theme = body.theme;
      config.revision++;
      return route.fulfill({ status: 204, headers: {
        'X-Kontora-Theme': config.theme, 'X-Kontora-Config-Revision': String(config.revision),
      } });
    }
    if (method === 'PUT' && path === '/api/config/raw') {
      const body = request.postDataJSON();
      assert.deepEqual(Object.keys(body).sort(), ['content', 'expected_content']);
      assert.equal(typeof body.content, 'string');
      assert.equal(typeof body.expected_content, 'string');
      mutations.push({ method, path, body });
      if (behavior.saveWait) await behavior.saveWait;
      if (behavior.conflictOnSave || body.expected_content !== rawConfig) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: 'Configuration changed before conditional write' }, 409);
      }
      if (behavior.saveFailure) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: behavior.saveFailure }, 503);
      }
      const response = behavior.saveResponse;
      const reloaded = !response || response.status === 204;
      const persisted = reloaded || (response.status === 500 && response.body?.code === 'config_saved_reload_failed');
      if (persisted) {
        rawConfig = body.content;
        configWrites.push(rawConfig);
      }
      // A partial save changes the file, not the running daemon's snapshot.
      if (reloaded) {
        const raw = yaml.parse(rawConfig, { merge: true });
        config.projects = appliedProjects(raw, config.home_dir);
        config.instance_color = raw.instance_color;
        if (options.settingsNotificationReload) config.default_notify = raw.notifications?.default_statuses;
        config.revision++;
      }
      if (!reloaded) {
        expectedHTTPFailures.push(base + path);
        return json(route, response.body, response.status);
      }
      return route.fulfill({ status: 204 });
    }
    if (method === 'POST' && path === '/api/tickets/upload') {
      assert.equal(request.headers()['x-kontora-confirm'], 'upload-tickets');
      const contentType = request.headers()['content-type'];
      assert.match(contentType, /^multipart\/form-data; boundary=/);
      const form = await new Response(request.postDataBuffer(), { headers: { 'Content-Type': contentType } }).formData();
      const files = [];
      for (const [field, file] of form) {
        assert.equal(field, 'files'); assert.equal(typeof file, 'object'); assert.match(file.name, /\.md$/i);
        files.push({ name: file.name, type: file.type, content: await file.text() });
      }
      assert.ok(files.length, 'Upload must contain Markdown files');
      uploads.push({ path, files });
      const response = structuredClone(behavior.uploadResponse);
      if (behavior.uploadWait) await behavior.uploadWait;
      if (response?.failure === 'network') { expectedHTTPFailures.push(base + path); return route.abort('failed'); }
      if (response) {
        if (response.status >= 400) expectedHTTPFailures.push(base + path);
        return route.fulfill(response);
      }
      // Deliberately no invented ticket import: callers provide the success
      // receipt (and records) they need. Failed requests never mutate records.
      expectedHTTPFailures.push(base + path);
      return json(route, { tickets: [], errors: files.map(file => ({ file: file.name, error: 'Fixture import not configured' })) }, 400);
    }
    if (method === 'POST' && path === '/api/attachments') {
      const q = new URL(request.url()).searchParams;
      const data = request.postDataBuffer() || Buffer.alloc(0);
      const sha256 = createHash('sha256').update(data).digest('hex');
      if (request.headers()['content-type'] !== 'application/octet-stream' || String(data.length) !== q.get('size') || sha256 !== q.get('sha256')) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: 'the upload does not match its size and SHA-256' }, 400);
      }
      const uploadID = createHash('md5').update('upload:' + fileUploads.size).digest('hex');
      fileUploads.set(uploadID, { name: q.get('name'), size: data.length, sha256, data });
      return json(route, { upload_id: uploadID }, 201);
    }
    const download = method === 'GET' && /^\/api\/tickets\/([^/]+)\/files\/([0-9a-f]{32})$/.exec(path);
    if (download) {
      const file = attachments.get(download[2]);
      if (!file || file.ticket !== download[1]) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: 'not found' }, 404);
      }
      return route.fulfill({ status: 200, headers: { ...authHeaders, 'Content-Disposition': `attachment; filename="${file.name}"` },
        contentType: 'application/octet-stream', body: file.data });
    }
    if (method === 'POST' && (path === '/api/templates/preview' || path === '/api/templates/create')) {
      const body = request.postDataJSON();
      const { preview_token: token, ...submitted } = body;
      // The daemon binds the reviewed metadata; the upload only carries the bytes.
      const uploadIDs = {};
      for (const [id, value] of Object.entries(submitted.inputs || {})) {
        if (value?.upload) {
          uploadIDs[id] = value.upload;
          const { upload, ...meta } = value;
          submitted.inputs = { ...submitted.inputs, [id]: meta };
        }
      }
      const preview = templatePreview(config, submitted);
      if (preview.error) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: preview.error }, 400);
      }
      if (path === '/api/templates/preview') return json(route, preview);
      if (behavior.createWait) await behavior.createWait;
      if (token !== preview.preview_token) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: 'the board, configuration, inputs or target changed after the preview; preview the ticket again' }, 409);
      }
      const inputs = { ...submitted.inputs };
      for (const [id, value] of Object.entries(inputs)) {
        const link = value?.head_repo && /\/([^/]+\/[^/]+)\/pull\/(\d+)/.exec(value.url);
        if (link) inputs[id] = { type: 'github_pr_ref', url: value.url, repo: link[1], number: Number(link[2]), title: '', state: value.state,
          head_repo: value.head_repo, head_branch: '', head_sha: value.sha, base_branch: '' };
      }
      for (const [id, uploadID] of Object.entries(uploadIDs)) {
        const upload = fileUploads.get(uploadID);
        assert.ok(upload && upload.sha256 === inputs[id].sha256, 'creation names the reviewed upload');
        const fileID = createHash('md5').update('file:' + attachments.size).digest('hex');
        attachments.set(fileID, { ...upload, ticket: `kon-created-${mutations.length}` });
        inputs[id] = { type: 'file', id: fileID, name: upload.name, size: upload.size, sha256: upload.sha256 };
      }
      const created = ticket(`kon-created-${mutations.length}`, preview.title, { template: body.template, pipeline: preview.pipeline,
        path: preview.path, branch: preview.branch, base_branch: preview.base_branch, status: preview.status, inputs,
        description: preview.body, description_tail: '', body: preview.body });
      put(created);
      if (created.status === 'todo') enqueued.push({ id: created.id, action: 'create' });
      mutations.push({ method, path, body, ticket: structuredClone(created) });
      return json(route, created, 201);
    }
    if (method === 'POST' && path === '/api/tickets') {
      if (behavior.createWait) await behavior.createWait;
      if (behavior.createFailure) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: behavior.createFailure }, 503);
      }
      const body = request.postDataJSON();
      assert.ok(body.title && body.path, 'Creation requires title and path');
      const created = ticket(`kon-created-${mutations.length}`, body.title, { ...body, description: body.body || '', description_tail: '', body: body.body || '' });
      if (body.parent) {
        assert.equal(records.get(key('primary', body.parent))?.kind, 'epic');
        created.parent = { id: body.parent };
      }
      put(created);
      if (created.status === 'todo') enqueued.push({ id: created.id, action: 'create' });
      mutations.push({ method, path, body, ticket: structuredClone(created) });
      return json(route, created, 201);
    }
    if (method === 'POST' && path === '/api/assistant/threads') {
      const body = request.postDataJSON();
      assert.deepEqual(Object.keys(body), ['autonomy']); assert.ok(['read', 'ask', 'auto'].includes(body.autonomy));
      const captured = structuredClone(body), failure = structuredClone(behavior.assistantCreateFailure);
      if (behavior.assistantCreateWait) await behavior.assistantCreateWait;
      if (failure) { expectedHTTPFailures.push(base + path); return json(route, { error: failure.error }, failure.status); }
      const id = 'c' + String(++createdThreads).padStart(15, '0');
      assert.ok(!assistantThreads.has(id), 'Fixture thread identities must be unique');
      const thread = { id, title: 'New fixture chat', autonomy: captured.autonomy, turns: 0, writes: 0,
        running: false, messages: [], events: [], created_at: stamp, updated_at: stamp };
      assistantThreads.set(id, thread); mutations.push({ method, path, body: captured });
      return json(route, thread, 201);
    }
    const gateMatch = path.match(/^\/api\/assistant\/gate\/([^/]+)$/);
    if (gateMatch && method === 'POST') {
      const thread = [...assistantThreads.values()].find(t => t.gate?.id === decodeURIComponent(gateMatch[1]));
      assert.ok(thread, 'Approval must name a recorded pending gate');
      const body = request.postDataJSON();
      assert.deepEqual(Object.keys(body), ['decision']);
      assert.ok(['approve', 'skip'].includes(body.decision));
      if (behavior.assistantGateWait) await behavior.assistantGateWait;
      delete thread.gate;
      mutations.push({ method, path, body });
      return route.fulfill({ status: 204 });
    }
    const assistantMatch = path.match(/^\/api\/assistant\/threads\/([^/]+)(?:\/(activity|stream|stop|messages|read))?$/);
    if (assistantMatch) {
      const id = decodeURIComponent(assistantMatch[1]), action = assistantMatch[2];
      const thread = assistantThreads.get(id);
      if (behavior.assistantMissingThreads.has(id)) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: 'Assistant thread not found' }, 404);
      }
      assert.ok(thread, `Unknown assistant thread: ${id}`);
      if (method === 'GET' && !action) {
        const { events, gate, unread, first_unread, read_through, ...info } = thread;
        return readResponse(route, path, info);
      }
      if (method === 'DELETE' && !action) {
        assert.equal(request.postData(), null);
        assistantThreads.delete(id);
        mutations.push({ method, path });
        return route.fulfill({ status: 204 });
      }
      if (method === 'POST' && action === 'messages') {
        const body = request.postDataJSON();
        assert.ok(body.text?.trim());
        assert.ok(['read', 'ask', 'auto'].includes(body.autonomy));
        assert.equal(typeof body.context, 'string');
        if (behavior.assistantMessageFailure) {
          expectedHTTPFailures.push(base + path);
          return json(route, { error: behavior.assistantMessageFailure }, 503);
        }
        thread.messages.push({ n: thread.messages.length + 1, text: body.text, at: stamp });
        thread.turns++;
        mutations.push({ method, path, body });
        return route.fulfill({ status: 204 });
      }
      if (method === 'GET' && action === 'activity') {
        const after = url.searchParams.get('after');
        assert.ok(after !== null && /^\d+$/.test(after), 'Assistant activity requires a numeric cursor');
        const limit = url.searchParams.get('limit');
        if (limit === '0') return readResponse(route, path, { running: thread.running, gate: thread.gate });
        const events = thread.events || [{ kind: 'text', text: `Recorded reply for ${thread.title}.` }];
        const offset = limit ? Math.max(0, events.length - Number(limit)) : 0;
        return readResponse(route, path, { running: thread.running, autonomy: thread.autonomy, messages: thread.messages,
          evidence: thread.evidence, gate: thread.gate, ...chatEventPage(events, offset, limit),
          partial: thread.running ? 'An explanation is still running.' : '', partial_gen: thread.running ? 1 : 0,
          ...chatReadState(thread) });
      }
      if (method === 'PATCH' && action === 'read') return markChatRead(route, path, thread);
      if (method === 'GET' && action === 'stream') {
        return route.fulfill({ contentType: 'text/event-stream', body: thread.running
          ? 'retry: 3600000\n\nevent: reset\ndata: {"gen":1,"text":"An explanation is still running."}\n\n'
          : 'event: done\ndata: {}\n\n' });
      }
      if (method === 'POST' && action === 'stop') {
        assert.ok(thread.running, 'Stop must target a running assistant thread');
        assert.equal(request.postData(), null);
        if (behavior.assistantStopFailure) {
          expectedHTTPFailures.push(base + path);
          return json(route, { error: behavior.assistantStopFailure }, 503);
        }
        thread.running = false;
        mutations.push({ method, path });
        return route.fulfill({ status: 204 });
      }
    }
    // Membership is stored on the child; ordering writes only the epic. Like
    // SetChildOrder, retain existing nonmembers, reject unresolved references,
    // and never infer membership from child_order. Held replies capture owners.
    const epicMatch = path.match(/^\/api\/tickets\/([^/]+)\/(parent|unparent|children)$/);
    if (epicMatch) {
      const record = records.get(key('primary', decodeURIComponent(epicMatch[1])));
      assert.ok(record, 'Epic operation requires an existing primary ticket');
      const action = epicMatch[2], body = request.postData() ? request.postDataJSON() : undefined;
      assert.equal(method, action === 'children' ? 'PUT' : 'POST');
      const failure = behavior.epicFailure;
      if (behavior.epicWait) await behavior.epicWait;
      const refuse = (error, status = 400) => {
        expectedHTTPFailures.push(base + path);
        return json(route, { error }, status);
      };
      if (failure) return refuse(failure);
      const before = structuredClone(record);
      if (action === 'children') {
        assert.deepEqual(Object.keys(body), ['children']);
        assert.equal(record.kind, 'epic');
        assert.ok(Array.isArray(body.children));
        if (body.children.some(id => id === record.id || !records.has(key('primary', id)))) return refuse('Unknown or invalid retained order reference');
        record.child_order = [...new Set(body.children)];
      } else if (action === 'parent') {
        assert.deepEqual(Object.keys(body), ['parent']);
        const parent = records.get(key('primary', body.parent));
        if (record.kind === 'epic' || parent?.kind !== 'epic') return refuse('Epics cannot nest; parent must be an epic');
        record.parent = { id: parent.id, title: parent.title, status: parent.status, kind: 'epic' };
      } else {
        assert.deepEqual(Object.keys(body || {}), ['expected_parent']);
        assert.ok(body.expected_parent, 'Unparent requires the reviewed epic');
        if (body.expected_parent !== record.parent?.id) return refuse('Parent changed; review its epic membership again', 409);
        delete record.parent;
      }
      mutations.push({ method, path, body, before, ticket: structuredClone(record) });
      // Relation endpoints acknowledge identity, not a replacement ticket.
      return json(route, { id: record.id });
    }
    const noteMatch = path.match(/^\/api(?:\/sources\/([^/]+))?\/tickets\/([^/]+)\/(note|notes\/([^/]+)(?:\/reactions(?:\/([^/]+))?)?)$/);
    if (noteMatch) {
      const folder = noteMatch[1] ? decodeURIComponent(noteMatch[1]) : 'primary';
      const record = records.get(key(folder, decodeURIComponent(noteMatch[2])));
      assert.ok(record, 'Notes require an existing source-qualified ticket');
      const body = request.postData() ? request.postDataJSON() : {};
      if (behavior.noteDispatchWait) await behavior.noteDispatchWait;
      const failure = behavior.noteFailure && (!behavior.noteFailure.path || behavior.noteFailure.path === path) ? behavior.noteFailure : null;
      if (failure || record.can_edit === false) {
        expectedHTTPFailures.push(base + path);
        return json(route, { error: failure?.error || 'Fixture ticket is read-only' }, failure?.status || 403);
      }
      const notes = record.notes ||= [];
      const resolveNote = ref => notes.find(n => n.id === ref);
      const mint = note => {
        if (note.id.startsWith('#')) {
          const oldID = note.id;
          do { note.id = `minted${++mintedNotes}fx`; } while (notes.some(n => n !== note && n.id === note.id));
          for (const reply of notes) if (reply.parent_id === oldID) reply.parent_id = note.id;
        }
        return note.id;
      };
      const note = resolveNote(decodeURIComponent(noteMatch[4] || ''));
      if (noteMatch[3] === 'note' && method === 'POST') {
        assert.ok(body.text?.trim());
        const parent = body.parent ? resolveNote(body.parent) : null;
        if (body.parent) { assert.ok(parent); mint(parent); }
        let id; do { id = `n${++mintedNotes}fx`; } while (notes.some(n => n.id === id));
        notes.push({ id, author: config.author || 'Browser author', author_kind: 'human',
          at: stamp, text: body.text, ...(parent ? { parent_id: parent.id } : {}), reactions: [] });
      } else {
        assert.ok(note, 'Conversation operation requires an existing note');
        if (noteMatch[3].includes('/reactions') || method === 'PATCH') mint(note);
        if (noteMatch[3].includes('/reactions')) {
          const emoji = noteMatch[5] ? decodeURIComponent(noteMatch[5]) : body.emoji;
          const actor = body.actor || url.searchParams.get('actor') || config.author || 'Browser author';
          assert.ok(emoji);
          const reactions = note.reactions ||= [];
          const previous = reactions.find(r => r.emoji === emoji);
          if (method === 'POST') {
            if (!previous) reactions.push({ emoji, actors: [actor] });
            else if (!previous.actors.includes(actor)) previous.actors.push(actor);
          } else {
            assert.equal(method, 'DELETE');
            if (previous) previous.actors = previous.actors.filter(a => a !== actor);
            note.reactions = reactions.filter(r => r.actors.length);
          }
        } else if (method === 'PATCH') {
          assert.equal(note.author, config.author || 'Browser author');
          assert.ok(body.text?.trim()); note.text = body.text; note.edited = true;
        } else {
          assert.equal(method, 'DELETE');
          assert.equal(note.author, config.author || 'Browser author');
          record.notes = notes.filter(n => n !== note && n.parent_id !== note.id);
        }
      }
      // ParseNotes exposes legacy references by their position in the whole
      // accepted note list. Deletion can therefore change #N without a mint.
      record.notes.forEach((note, index) => { if (note.id.startsWith('#')) note.id = `#${index}`; });
      // Notes update the protected tail, never the description. Retain its audit suffix.
      const audit = record.description_tail.slice(record.description_tail.indexOf('## Audit'));
      record.description_tail = '\n## Notes\n\n' + record.notes.map(n => `**${n.at} · ${n.author} · ${n.id}**\n\n${n.text}`).join('\n\n') + '\n\n' + audit;
      record.body = record.description + record.description_tail;
      mutations.push({ method, path, body, ticket: structuredClone(record) });
      const snapshot = structuredClone(record);
      if (behavior.noteWait) await behavior.noteWait;
      if (behavior.noteLoseResponse && (!behavior.noteLoseResponse.path || behavior.noteLoseResponse.path === path)) {
        expectedHTTPFailures.push(base + path); return route.abort('failed');
      }
      return json(route, snapshot);
    }
    const serverConfig = method === 'GET' && path.match(/^\/api\/servers\/(server-[^/]+)\/config$/);
    if (serverConfig) {
      const server = serverFor(serverConfig[1]);
      assert.ok(server, `Unknown or offline server: ${path}`);
      return readResponse(route, path, { ...config, instance_name: server.name });
    }
    const exactPrimary = method === 'GET' && path.match(/^\/api\/ticket\/([^/]+)$/);
    const match = exactPrimary ? [path, undefined, exactPrimary[1]] : serverTicket ||
      path.match(/^\/api(?:\/sources\/([^/]+))?\/tickets\/([^/]+)(?:\/(cost|chain|changes|logs|activity|claim|move|pause|retry|init|run|schedule|set-stage|review-outcome|review-complete|edit))?$/);
    if (match) {
      const folder = match[1] ? decodeURIComponent(match[1]) : 'primary';
      const id = decodeURIComponent(match[2]), action = match[3];
      const record = records.get(key(folder, id));
      if (serverTicket) {
        assert.ok(serverFor(folder), `Unknown or offline server: ${path}`);
        assert.equal(method, ['run', 'review-complete'].includes(action) ? 'POST' : 'GET');
      } else assert.ok(!folder.startsWith('server-'), `Server cannot use folder routes: ${path}`);
      const owner = folder === 'primary' || !!serverTicket;
      if (owner && method === 'GET' && action === 'review-outcome' && record) {
        return readResponse(route, path, reviewOutcome(record));
      }
      const missingRoute = id === 'kon-deleted' && (!action || action === 'cost' || action === 'chain' || openingChanges);
      if (folder === 'primary' && !record && method === 'GET' && (action === 'review-outcome' || exactPrimary || missingRoute)) {
        expectedHTTPFailures.push(url.href);
        return json(route, { error: 'Ticket not found' }, 404);
      }
      assert.ok(record, `Unknown source-qualified ticket: ${folder}/${id}`);
      if (method === 'GET' && !action) {
        const detail = isArchived(record) ? { ...record, status: 'archived', archived_from: record.archived_from ??
          (['archived', 'closed'].includes(record.status) ? '' : record.status) } : { ...record };
        const view = url.searchParams.get('view');
        assert.ok([null, 'compact', 'overview'].includes(view));
        detailReads.push({ folder, id, view });
        if (view === 'overview' && ['human_review', 'done'].includes(detail.status) && !active(detail) &&
            detail.kind !== 'epic' && detail.history?.length && detail.summary) {
          detail.document_deferred = true;
          detail.note_count = (detail.notes || []).filter(note => !note.parent_id).length;
          for (const field of ['body', 'description', 'description_tail', 'notes']) delete detail[field];
        } else if (view && typeof detail.description === 'string' && typeof detail.description_tail === 'string') {
          delete detail.body;
        }
        if (!owner) delete detail.review_revision;
        const moving = !owner && record.can_claim;
        if (record.kontora && (moving || (owner && record.status === 'open' && !record.scheduled_at))) {
          detail.run_preview ??= runPreview(record, moving);
        }
        if (!detail.document_deferred) detail.edit_revision = editRevision(record);
        return readResponse(route, path, detail);
      }
      if (method === 'PUT' && (!action || action === 'edit')) {
        const body = request.postDataJSON();
        if ('description' in body && record.can_edit !== false) assert.equal(action, 'edit');
        assert.ok(!('body' in body), 'Description edits must not replace the protected tail');
        if (behavior.editWait) await behavior.editWait;
        if (record.can_edit === false) {
          expectedHTTPFailures.push(base + path);
          return json(route, { error: 'Fixture ticket is read-only' }, 403);
        }
        if ('description' in body) {
          descriptionWrites.push({ method, path, body });
          const failure = behavior.descriptionFailure;
          if (behavior.descriptionWait) await behavior.descriptionWait;
          if (failure) {
            expectedHTTPFailures.push(base + path);
            return json(route, { error: failure }, 503);
          }
        }
        const { expected_edit_revision, ...patch } = body;
        if (action === 'edit' && expected_edit_revision !== editRevision(record)) {
          expectedHTTPFailures.push(base + path);
          return json(route, { error: 'Ticket changed' }, 409);
        }
        Object.assign(record, patch);
        record.body = record.description + record.description_tail;
        mutations.push({ method, path, body, ticket: structuredClone(record) });
        return json(route, { ...record, edit_revision: editRevision(record) });
      }
      if (method === 'POST' && action === 'claim') {
        assert.notEqual(folder, 'primary');
        const body = request.postDataJSON();
        assert.deepEqual(Object.keys(body), body.settings ? ['revision', 'settings'] : ['revision']);
        if (!record.can_claim || body.revision !== record.revision || records.has(key('primary', id))) {
          expectedHTTPFailures.push(base + path);
          return json(route, { error: 'The source ticket changed or cannot be moved' }, 409);
        }
        const settings = body.settings || {};
        assert.ok(Object.keys(settings).every(field => ['pipeline', 'agent', 'path', 'branch', 'base_branch', 'notify', 'notify_channels'].includes(field)));
        const moved = { ...record, source: 'primary', status: 'open', stage: '', can_claim: false, can_control: true, execution_active: false,
          ...settings, ...options.claimOverrides };
        if ('pipeline' in settings) moved.stages = config.pipeline_infos.find(info => info.name === moved.pipeline)?.stages || [];
        if ('agent' in settings) {
          moved.agent_override = !!moved.agent;
          moved.agent ||= config.default_agent || config.agents[0];
        }
        if (body.settings) delete moved.run_preview;
        for (const field of ['scheduled_at', 'revision', 'claim_warnings']) delete moved[field];
        records.delete(key(folder, id));
        put(moved);
        mutations.push({ method, path, body, ticket: structuredClone(moved) });
        return json(route, body.settings && moved.kontora ? { ...moved, run_preview: runPreview(moved) } : moved);
      }
      if (method === 'POST' && action === 'move' && folder !== 'primary') {
        const body = request.postDataJSON();
        assert.deepEqual(Object.keys(body), ['status']);
        assert.ok(record.move_statuses?.includes(body.status), 'Status must be allowed for this secondary ticket');
        record.move_statuses = record.move_statuses.filter(status => status !== body.status).concat(record.status);
        record.status = body.status;
        delete record.scheduled_at;
        mutations.push({ method, path, body, ticket: structuredClone(record) });
        return json(route, record);
      }
      assert.ok(owner, 'Folder tickets cannot use control/output endpoints');
      if (method === 'GET') {
        switch (action) {
          case 'cost': if (options.costs?.[id]) return readResponse(route, path, options.costs[id]);
            if (id === 'kon-live') return json(route, { id, cost_usd: '0.42', tracked_runs: 3, priced_runs: 2,
            stages: [{ name: 'plan', cost_usd: '0.30', tracked_runs: 1, priced_runs: 1 },
              { name: 'code', cost_usd: '0.12', tracked_runs: 2, priced_runs: 1 }], runs: [] });
            return json(route, { id, cost_usd: record.history.length || active(record) ? '0.12' : null,
            tracked_runs: record.history.length || (active(record) ? 1 : 0),
            priced_runs: record.history.length || (active(record) ? 1 : 0), stages: [], runs: [] });
          case 'chain': return json(route, options.chains?.[id] || { id, nodes: [], verdict: 'ready', total: 0, done: 0, position: 0, path_length: 0, goal: '', cycle: [] });
          case 'changes': {
            if (openingChanges && isArchived(record)) return route.fulfill({ status: 204 });
            const refs = openingChanges ? { id, path: record.path || '', base_branch: record.base_branch || '' } : {};
            const failure = behavior.changesFailure;
            if (behavior.changesWait) await behavior.changesWait;
            if (failure) {
              expectedHTTPFailures.push(url.href);
              return json(route, { error: failure }, 503);
            }
            const changes = options.changes?.[artifactKey(record)] || { base: 'main', branch: record.branch || '', files: [], commits: [] };
            return readResponse(route, path, { ...changes, ...refs });
          }
          case 'logs': {
            if (!options.distinctRaw) return readResponse(route, path, { content: `${id} ${url.searchParams.get('stage') || 'code'} fixture log revision ${behavior.outputRevision}\n` });
            const stage = url.searchParams.get('stage');
            const runText = url.searchParams.get('run');
            const stageOnly = url.searchParams.get('stage_only') === 'true';
            assert.ok(stage, 'Distinct raw fixtures require a stage');
            assert.ok(runText === null || /^(0|[1-9]\d*)$/.test(runText), 'Raw run must be a nonnegative occurrence');
            const occurrences = (record.history || []).filter(h => h.stage === stage);
            const latest = active(record) && record.stage === stage ? occurrences.length : occurrences.length - 1;
            const run = runText === null ? latest : Number(runText), outputKey = `${artifactKey(record)}/${stage}/${run}`;
            const failure = behavior.rawFailures.get(outputKey);
            artifactReads.push({ id, stage, run, raw: true, stageOnly });
            if (failure || occurrences[run]?.imported || !rawOutputs.has(outputKey)) {
              expectedHTTPFailures.push(url.href);
              return json(route, { error: failure?.error || 'Exact raw run output unavailable' }, failure?.status || 404);
            }
            return readResponse(route, path, { content: rawOutputs.get(outputKey) });
          }
          case 'activity': {
            const stage = url.searchParams.get('stage'), run = Number(url.searchParams.get('run') || 0);
            artifactReads.push({ id, stage, run });
            const occurrences = (record.history || []).filter(h => h.stage === stage);
            if (occurrences[run]?.imported) throw new Error(`Imported history has no local artifact: ${id}/${stage}/${run}`);
            const events = options.artifacts?.[`${artifactKey(record)}/${stage}/${run}`] || behavior.activityEvents || [{ kind: 'text', text: `Fixture activity revision ${behavior.outputRevision}` }];
            const limit = Number(url.searchParams.get('limit'));
            const before = Number(url.searchParams.get('before')) || events.length;
            if (limit && (events.length > 200 || events.some(e => e.result?.length > 256)) && !readQueues.get(path)?.length) {
              const offset = Math.max(0, before - limit);
              const read = e => e?.tool?.toLowerCase() === 'read' && e.result_state === 'ok';
              let prior_reads = 0;
              while (read(events[offset]) && read(events[offset - prior_reads - 1])) prior_reads++;
              let step_start = offset;
              while (step_start && events[step_start].kind === 'tool' && events[step_start - 1].kind !== 'model') step_start--;
              if (url.searchParams.has('before')) assert.equal(request.headers()['if-match'], '"fixture-tape"');
              const deferred_results = [];
              const page = events.slice(offset, before).map((event, i) => {
                if (url.searchParams.get('results') !== 'defer' || !(event.result?.length > 256)) return event;
                deferred_results.push(offset + i);
                return { ...event, result: undefined };
              });
              return route.fulfill({ json: { live: active(record), source: 'events', offset, prior_reads, step_start, deferred_results,
                tape: { events: page, model: events.findLast(event => event.kind === 'model')?.model } },
                headers: { ...authHeaders, ETag: '"fixture-tape"' } });
            }
            return readResponse(route, path, { live: active(record), source: 'events',
              tape: { events, model: events.findLast(event => event.kind === 'model')?.model } });
          }
        }
      }
      if (method === 'POST' && action === 'review-complete') {
        const body = request.postDataJSON();
        assert.deepEqual(Object.keys(body), ['review_revision']);
        assert.ok(typeof body.review_revision === 'string' && body.review_revision);
        reviewCompletions.push({ path, body });
        if (record.status !== 'human_review' || !record.kontora || !record.can_control || active(record) || isArchived(record) ||
            !record.final_summary?.trim() || record.review_revision !== body.review_revision) {
          expectedHTTPFailures.push(url.href);
          return json(route, { error: 'The reviewed ticket or outcome changed' }, 409);
        }
        const disconnect = behavior.reviewTransportFailures.get(path);
        behavior.reviewTransportFailures.delete(path);
        const loseResponse = () => {
          expectedHTTPFailures.push(url.href);
          return route.abort('failed');
        };
        if (disconnect === 'before-write') {
          if (behavior.lifecycleAckWait) await behavior.lifecycleAckWait;
          return loseResponse();
        }
        const before = structuredClone(record);
        const updated = { ...before, status: 'done', execution_active: false, last_error: '', completed_at: stamp, updated_at: stamp };
        for (const field of ['review_revision', 'scheduled_at', 'annotation_return_status']) delete updated[field];
        put(updated);
        mutations.push({ method, path, body, before, ticket: structuredClone(updated) });
        if (behavior.lifecycleAckWait) await behavior.lifecycleAckWait;
        if (disconnect === 'after-write') return loseResponse();
        return json(route, updated);
      }
      if (method === 'POST' && ['move', 'pause', 'retry', 'init', 'run', 'schedule', 'set-stage'].includes(action)) {
        const body = request.postData() ? request.postDataJSON() : {};
        if (behavior.lifecycleWait) await behavior.lifecycleWait;
        const refuse = (message, status = 400) => {
          expectedHTTPFailures.push(base + path);
          return json(route, { error: message }, status);
        };
        if (behavior.lifecycleRefusals.has(path)) return refuse(behavior.lifecycleRefusals.get(path), 409);
        if (behavior.lifecycleFailure) return refuse(behavior.lifecycleFailure);
        if (record.archived_at || record.status === 'archived') return refuse('Ticket is archived');
        if (record.kind === 'epic' && record.epic_mode === 'passive') return refuse('Passive epic status is derived');
        if (!record.can_control) return refuse('Ticket is not controllable');
        const before = structuredClone(record);
        if (action === 'schedule') {
          if (active(record)) return refuse('Cannot schedule a running ticket', 409);
          if (body.clear === true) {
            assert.deepEqual(Object.keys(body), ['clear']);
            delete record.scheduled_at;
          } else {
            assert.deepEqual(Object.keys(body), ['scheduled_at']);
            const at = Date.parse(body.scheduled_at);
            if (typeof body.scheduled_at !== 'string' ||
                !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(body.scheduled_at) || !Number.isFinite(at)) {
              return refuse('scheduled_at must be an RFC 3339 timestamp');
            }
            if (at < (options.scheduleNow ?? Date.now()) - 60_000) return refuse('scheduled_at is in the past');
            if (!record.kontora || record.kind === 'epic' || !['open', 'todo'].includes(record.status)) {
              return refuse('Schedule requires an initialized open or todo ticket', 409);
            }
            record.scheduled_at = new Date(at).toISOString().replace(/\.\d{3}Z$/, 'Z');
            record.status = 'open';
          }
        } else if (action === 'set-stage') {
          assert.deepEqual(Object.keys(body), ['stage']);
          if (active(record) || !record.stages?.includes(body.stage)) return refuse('Invalid stage change');
          record.stage = body.stage;
          record.attempt = 0;
        } else if (action === 'move') {
          assert.deepEqual(Object.keys(body), ['status'], 'A move is not an execution settings update');
          if (!['open', 'todo', 'paused', 'human_review', 'done', 'cancelled', ...config.custom_statuses].includes(body.status)) return refuse('Invalid status');
          if (record.status === body.status) return refuse('Ticket already has that status');
          if (body.status === 'paused' && ['done', 'cancelled'].includes(record.status)) return refuse('Use retry to reopen');
          record.status = body.status;
          record.kontora = true;
          record.last_error = '';
          delete record.annotation_return_status;
          if (body.status !== 'open') delete record.scheduled_at;
          if (body.status === 'done') record.completed_at = stamp;
          // SetStatus cancels/reconciles, but never enqueues or resets stage/attempt.
        } else if (action === 'pause') {
          if (!active(record) && record.status !== 'todo') return refuse('Ticket is not running');
          record.status = 'paused'; delete record.scheduled_at;
        } else {
          if (active(record)) return refuse('Ticket is already running');
          if (action === 'retry' && (!record.kontora || record.status === 'todo')) return refuse('Cannot retry this status');
          if (action === 'run' && (!record.kontora || !['open', 'todo'].includes(record.status))) return refuse('Run requires an initialized open or todo ticket');
          if (action === 'run') {
            assert.deepEqual(body, {}, 'Run uses saved ticket settings');
            Object.assign(record, { status: 'todo', last_error: '' });
          } else {
            Object.assign(record, body, { status: body.status || 'todo', attempt: 0, last_error: '' });
          }
          delete record.scheduled_at;
          pickupRequests.push({ id, action });
          if (record.status === 'todo' && !behavior.pickupBlocked?.has(id)) enqueued.push({ id, action });
        }
        record.execution_active = false; // Mutations park/queue; only a later daemon claim makes execution active.
        const snapshot = structuredClone(record);
        mutations.push({ method, path, body, before, ticket: snapshot });
        const failedAck = behavior.lifecyclePostWriteFailures.get(path);
        behavior.lifecyclePostWriteFailures.delete(path);
        if (behavior.lifecycleAckWait) await behavior.lifecycleAckWait;
        if (failedAck) {
          if (failedAck.failure !== 'network') return refuse(failedAck.error ?? 'Lifecycle response failed after write', 503);
          expectedHTTPFailures.push(base + path);
          return route.abort('failed');
        }
        return json(route, snapshot);
      }
    }
    throw new Error(`Unmodelled API request: ${method} ${url}`);
  }

  async function themedDocument(route, url) {
    assert.ok(themeModes.has(config.theme), `Unexpected fixture theme: ${config.theme}`);
    const response = await route.fetch({ url, maxRedirects: 0 });
    assert.equal(response.status(), 200, `Could not read embedded document: ${url}`);
    const body = await response.text();
    const marker = /(<html\b[^>]*\bdata-theme-preference=")(system|light|dark)(")/;
    assert.match(body, marker, 'Embedded document must declare a theme preference on <html>');
    const headers = response.headers();
    for (const header of ['content-encoding', 'content-length', 'etag']) delete headers[header];
    return route.fulfill({ response, headers, body: body.replace(marker, (_, prefix, _mode, suffix) => prefix + config.theme + suffix) });
  }

  async function install(context, testName = '') {
    // Delay JSON decoding, not arbitrary app state. Headers and wire bytes have
    // already arrived; tests release this second boundary independently.
    await context.exposeBinding('__fixtureDecode', async (_source, id) => {
      const held = heldReads.find(read => read.decodeID === id);
      assert.ok(held, `Unknown decode gate: ${id}`);
      held.signalDecoding(); await held.body.promise;
    });
    const startupMethods = {
      [boardQueryPath]: 'POST', '/api/bootstrap': 'POST', [ticketLookupPath]: 'POST', '/api/automations': 'GET',
      '/api/assistant': 'GET', '/api/assistant/companion': 'GET', '/api/whats-new': 'GET',
    };
    await context.addInitScript(({ base, materializeBodies, startupMethods, testName }) => {
      const nativeFetch = window.fetch;
      const startupReads = new Set();
      let unloading = false;
      window.__fixtureDrainStartupReads = async () => {
        unloading = true;
        await Promise.allSettled(startupReads);
      };
      window.fetch = async (input, init) => {
        const inputRequest = input instanceof Request ? input : null;
        const url = URL.parse(inputRequest?.url ?? input, location.href);
        const isApi = url?.origin === base && url.pathname.startsWith('/api/');
        const method = init?.method ?? inputRequest?.method ?? 'GET';
        const startupRead = isApi && startupMethods[url.pathname] === method;
        if (startupRead && unloading) throw new DOMException('Fixture document is unloading', 'AbortError');
        if (isApi && testName) {
          const headers = new Headers(init?.headers ?? inputRequest?.headers);
          headers.set('X-Kontora-Browser-Fixture', testName);
          init = { ...init, headers };
        }
        if (materializeBodies && init?.body instanceof FormData) {
          // WebKit omits file parts from intercepted FormData bodies.
          const body = new Response(init.body);
          const headers = new Headers(init.headers);
          if (!headers.has('Content-Type')) headers.set('Content-Type', body.headers.get('Content-Type'));
          init = { ...init, headers, body: await body.arrayBuffer() };
        } else if (materializeBodies && init?.body instanceof Blob) {
          // WebKit also omits Blob bodies. Reading one through a Response would
          // load its blob: URL, which the route below rejects.
          const headers = new Headers(init.headers);
          if (!headers.has('Content-Type') && init.body.type) headers.set('Content-Type', init.body.type);
          init = { ...init, headers, body: await init.body.arrayBuffer() };
        }
        const request = nativeFetch(input, init);
        if (startupRead) startupReads.add(request);
        let response;
        try { response = await request; }
        finally { if (startupRead) startupReads.delete(request); }
        if (response.headers.get('X-Fixture-Status') === '304') {
          const headers = new Headers(response.headers);
          headers.delete('X-Fixture-Status');
          response = new Response(null, { status: 304, headers });
        }
        const id = response.headers.get('X-Fixture-Decode');
        if (id !== null) {
          // Let tests wait for late bodies to settle, including fetches aborted during navigation.
          const pending = window.__fixturePendingDecodes ??= new Set();
          for (const method of ['json', 'text']) {
            const decode = response[method].bind(response);
            response[method] = async () => {
              const read = window.__fixtureDecode(id).then(decode);
              pending.add(read);
              try { return await read; } finally { pending.delete(read); }
            };
          }
        }
        return response;
      };
    }, { base, materializeBodies: engine === 'webkit', startupMethods, testName: encodeURIComponent(testName) });
    // Install BOTH interception layers before creating/navigating the page.
    // No catch-all API success, external fallthrough, service worker or live WS.
    await context.route('**/*', async route => {
      const request = route.request(), url = new URL(request.url());
      try {
        assert.equal(url.origin, base, `External request: ${url}`);
        if (url.protocol === 'blob:') {
          // WebKit intercepts Raw log popups even though Blob URLs never reach the server.
          assert.equal(request.method(), 'GET');
          assert.ok(request.isNavigationRequest(), `Unexpected Blob request: ${url}`);
          return await route.continue();
        }
        if (url.pathname.startsWith('/api/')) return await api(route, url);
        if (pocketID && (url.pathname === pocketIDStart || url.pathname === pocketIDLogout)) {
          if (url.pathname === pocketIDLogout && pocketID.logoutStatus >= 400) expectedHTTPFailures.push(url.href);
          return await route.continue();
        }
        if (!pocketID && url.pathname === '/' && url.searchParams.has('token')) {
          assert.equal(request.method(), 'GET'); assert.ok(request.isNavigationRequest());
          assert.deepEqual([...url.searchParams.keys()], ['token']);
          const token = url.searchParams.get('token'), accepted = token === behavior.authToken;
          authNavigations.push({ token, accepted });
          if (accepted) {
            behavior.authRequired = false;
            // WebKit cannot fulfill redirects. The test server sends the 303.
            return await route.continue();
          }
          // The real server still serves index.html for a rejected token. Fetch
          // only that fixed embedded asset, never the token-bearing URL.
          return await themedDocument(route, base + '/');
        }
        assert.equal(request.method(), 'GET');
        if (url.pathname === '/' || url.pathname === '/index.html') return await themedDocument(route, base + url.pathname);
        // index.html names its scripts and stylesheets with a ?v= content hash.
        const terminalRetry = /^\/vendor\/(xterm|addon-(fit|unicode11|webgl))@[^/]+\/[^/]+\.mjs$/.test(url.pathname) && /^\?retry=\d+$/.test(url.search);
        assert.ok(assets.has(url.pathname) && (!url.search || /^\?v=[0-9a-f]+$/.test(url.search) || terminalRetry), `Unknown asset: ${url}`);
        if (url.pathname === '/vendor/xterm@6.0.0/xterm.css') {
          stylesheetRequests.push(url.href);
          if (behavior.stylesheetFailures > 0) {
            behavior.stylesheetFailures--; expectedHTTPFailures.push(url.href);
            return await route.fulfill({ status: 503, contentType: 'text/css', body: '' });
          }
        }
        return await route.continue();
      } catch (error) {
        violations.push(error.message);
        await route.abort('blockedbyclient');
      }
    });
    await context.routeWebSocket('**/*', ws => {
      try {
        const url = new URL(ws.url());
        assert.equal(url.origin, base.replace('http:', 'ws:'));
        const subject = [...records.values()].find(record => active(record) && (record.source === 'primary'
          ? url.pathname === '/ws/terminal/' + encodeURIComponent(record.id)
          : serverFor(record.source) && url.pathname === detailPath(record.source, record.id) + '/terminal'));
        assert.ok(subject || /^\/ws\/automations\/[^/]+\/\d+$/.test(url.pathname), `Unknown socket: ${url}`);
        const paneStream = !url.pathname.startsWith('/ws/automations/');
        if (!paneStream) {
          const [, , , id, n] = url.pathname.split('/');
          const row = definitions.get(id); assert.ok(row?.running); assert.equal(Number(n), row.current_run.n);
        }
        assert.ok([...url.searchParams.keys()].every(k => ['cols', 'rows', 'rw', 'stream'].includes(k)));
        assert.equal(url.searchParams.get('stream'), paneStream ? 'pane' : null);
        assert.ok(Number(url.searchParams.get('cols')) > 0 && Number(url.searchParams.get('rows')) > 0);
        const socketIndex = sockets.length;
        sockets.push(url);
        socketRoutes.push(ws);
        // Do not call connectToServer(): there is no terminal server at all.
        const ticketID = paneStream ? artifactKey(subject) : null;
        const snapshots = options.terminalSnapshots;
        const transcript = ticketID !== null && snapshots && Object.hasOwn(snapshots, ticketID) ? snapshots[ticketID] : undefined;
        let writable = url.searchParams.get('rw') === '1';
        const snapshot = (cols, rows) => {
          terminalSnapshotRows.set(ws, rows);
          const marker = terminalMarkers.get(ws);
          const content = transcript ?? ('Offline fixture terminal\r\n$ ' + (behavior.bracketedPaste ? '\x1b[?2004h' : ''));
          const bytes = Buffer.from(content + (marker ? `\x1b[${rows};1H${marker}` : ''));
          if (paneStream) ws.send(JSON.stringify({ type: 'reset', cols, rows, bytes: bytes.length }));
          for (let offset = 0; offset < bytes.length; offset += 32768) ws.send(bytes.subarray(offset, offset + 32768));
        };
        ws.onMessage(message => {
          try {
            const data = JSON.parse(String(message));
            assert.ok(['resize', 'input'].includes(data.type) || (paneStream && ['mode', 'history'].includes(data.type)));
            messages.push({ url, writable, ...data });
            if (data.type === 'mode') {
              assert.equal(typeof data.rw, 'boolean');
              writable = data.rw;
            } else if (data.type === 'history') {
              assert.ok(options.onTerminalHistory);
              options.onTerminalHistory(ws);
            } else if (data.type === 'resize') {
              assert.ok(Number.isInteger(data.cols) && data.cols > 0 && Number.isInteger(data.rows) && data.rows > 0);
              if (behavior.holdResizes) pendingResizes.push({ url, ...data, reset: () => snapshot(data.cols, data.rows) });
              else snapshot(data.cols, data.rows);
            } else {
              assert.equal(typeof data.data, 'string');
              assert.equal(writable, true, 'Input requires a writable fixture stream');
              // Reconnects can reuse the URL; index identifies the actual route that received input.
              terminalInputs.push({ socketIndex, url, data: data.data });
            }
          } catch (error) { violations.push(error.message); }
        });
        snapshot(Number(url.searchParams.get('cols')), Number(url.searchParams.get('rows')));
      } catch (error) {
        violations.push(error.message);
        ws.close({ code: 1008, reason: 'Unknown fixture socket' });
      }
    });
    // Routed WebSockets open immediately. Hold the application's open callback
    // and readyState together to exercise a connection still in progress.
    await context.addInitScript(clipboardUnavailable => {
      const clipboard = clipboardUnavailable ? undefined : { writeText: async text => { window.__fixtureCopied = text; } };
      Object.defineProperty(navigator, 'clipboard', { value: clipboard });
      const Socket = window.WebSocket;
      window.__fixtureSockets = [];
      window.__fixturePendingOpens = [];
      window.WebSocket = class extends Socket {
        constructor(...args) {
          super(...args);
          window.__fixtureSockets.push(this);
          const descriptor = Object.getOwnPropertyDescriptor(this, 'onopen');
          let handler;
          const deliver = event => {
            if (window.__fixtureHoldOpen) {
              const readyState = Object.getOwnPropertyDescriptor(this, 'readyState');
              Object.defineProperty(this, 'readyState', { configurable: true, value: Socket.CONNECTING });
              window.__fixturePendingOpens.push(() => {
                if (readyState) Object.defineProperty(this, 'readyState', readyState);
                else delete this.readyState;
                handler?.call(this, event);
              });
            } else handler?.call(this, event);
          };
          if (descriptor?.set) {
            Object.defineProperty(this, 'onopen', { configurable: true, set(fn) { handler = fn; descriptor.set.call(this, deliver); } });
          } else {
            Object.defineProperty(this, 'onopen', { configurable: true, set(fn) { handler = fn; } });
            this.addEventListener('open', deliver);
          }
        }
      };
    }, options.clipboardUnavailable ?? false);
  }
  return { install, api, config, configWrites, records, fileUploads, attachments, definitions, runs, receipts, runReceipts, assistantThreads, botChats, requests, mutations, sockets, socketRoutes, messages, violations, behavior, expectedHTTPFailures, releaseConfig, descriptionWrites, pendingResizes, terminalMarkers, writeTerminalMarker,
    holdSnapshot, holdDetail, holdRead, pendingSnapshot, releaseReads, pickupRequests, enqueued, artifactReads, terminalInputs,
    boardQueries, archiveQueries, ticketLookups, reviewCompletions, detailReads,
    uploads, stylesheetRequests, authNavigations, rawOutputs,
    get rawConfig() { return rawConfig; }, set rawConfig(content) { rawConfig = content; } };
}

export async function unloadFixtureDocuments(context) {
  // Chromium can send in-flight fetches after the document loses its routes.
  const results = await Promise.allSettled(context.pages().filter(page => !page.isClosed()).map(async page => {
    await page.evaluate(() => window.__fixtureDrainStartupReads?.());
    await page.goto('about:blank');
  }));
  const errors = results.filter(result => result.status === 'rejected').map(result => result.reason);
  if (errors.length) throw new AggregateError(errors, 'Could not unload fixture documents');
}

export function fixtureSession(context, environment, options = {}, fixture = fixtures(environment, options)) {
  const errors = [];
  const { base } = environment;

  async function preparePage() {
    await fixture.install(context, options.testName);
    if (options.noNavigation) await context.addInitScript(() => {
      Object.defineProperty(window, 'navigation', { configurable: true, value: undefined });
    });
    if (options.nativeAgentPicker) await context.addInitScript(() => {
      Object.defineProperty(HTMLElement.prototype, 'showPopover', { configurable: true, value: undefined });
    });
    await context.addInitScript(({ sidebar, savedThread, assistantOpen, preserveChatStorage, base, pocketID }) => {
      // Teardown navigates to an opaque about:blank document with no storage.
      if (location.origin !== base) return;
      if (!preserveChatStorage || localStorage.getItem('kontora-assistant-open') === null) {
        localStorage.setItem('kontora-assistant-open', assistantOpen ? '1' : '0');
      }
      if (savedThread) localStorage.setItem('kontora-assistant-thread', savedThread);
      localStorage.setItem('kontora-sidebar-hidden', sidebar ? '0' : '1');
      window.__fixtureSSE = [];
      window.EventSource = class extends EventTarget {
        constructor(url) {
          super(); this.url = url; this.closed = false; window.__fixtureSSE.push(this);
          fetch(url).then(response => {
            if (this.closed) return;
            if (pocketID && !response.ok) this.onerror?.();
            else { this.emit('open'); this.opened = true; }
          });
        }
        emit(type, data = {}) { if (!this.closed) this.dispatchEvent(new MessageEvent(type, { data: JSON.stringify(data) })); }
        close() { this.closed = true; }
      };
    }, { sidebar: options.sidebar, savedThread: options.savedThread, assistantOpen: options.assistantOpen,
      preserveChatStorage: !!options.preserveChatStorage, base, pocketID: !!options.pocketID });
    const page = await context.newPage();
    page.setDefaultTimeout(4000);
    page.setDefaultNavigationTimeout(15000);
    // WebKit reports a same-origin fetch that a reload, an abort or the teardown
    // navigation cancels as an access control failure, sometimes as a page error.
    // Same-origin requests have no access control checks, and routing still
    // records every unexpected request.
    const cancelledFetch = text => {
      const match = /^Fetch API cannot load (\S+) due to access control checks\./.exec(text);
      return !!match && new URL(match[1]).origin === base;
    };
    page.on('pageerror', error => {
      const text = error.stack || error.message;
      if (!cancelledFetch(text)) errors.push(text);
    });
    page.on('console', msg => {
      if (msg.type() !== 'error') return;
      if (msg.text().startsWith('Failed to load resource:') && fixture.expectedHTTPFailures.includes(msg.location().url)) return;
      if (!cancelledFetch(msg.text())) errors.push(msg.text());
    });
    return page;
  }

  async function navigate(page) {
    await options.beforeNavigation?.(page, fixture);
    await page.goto(base + (options.search ? '/' + options.search : '') + (options.hash || ''), { waitUntil: 'domcontentloaded' });
    await options.beforeReady?.(page, fixture);
    await ready(page);
  }

  function check() {
    assert.deepEqual(fixture.violations, [], 'Unexpected requests (all must be explicitly modelled)');
    assert.deepEqual(errors, [], 'Browser/Alpine/console errors');
  }

  async function unload() {
    fixture.releaseConfig();
    try {
      await fixture.releaseReads();
    } finally {
      await unloadFixtureDocuments(context);
    }
    check();
  }

  return { fixture, preparePage, navigate, check, unload };
}

export async function ready(page) {
  await page.waitForFunction(() => {
    if (!window.Alpine) return false;
    const app = Alpine.$data(document.body);
    return !app.loading && app.screenLoading !== app._navigationSeq && app._applyingRoute === null && !app.detailLoading && !app.settingsLoading && !app.automationsLoading && !app.archiveDetailLoading;
  });
  await page.evaluate(() => document.fonts.ready);
}
export async function routeTo(page, route) {
  await ready(page);
  await page.evaluate(route => { location.hash = route; }, route);
  if (route === '#/settings') route = '#/settings/general';
  await page.waitForFunction(route => {
    const app = Alpine.$data(document.body);
    return location.hash === route && app.routeHash() === route && app._applyingRoute === null;
  }, route);
  await ready(page);
}
export async function openTicket(page, id, folder = 'primary') {
  await routeTo(page, folder === 'primary' ? `#/t/${id}` : `#/s/${folder}/t/${id}`);
  await page.waitForFunction(({ id, folder }) => {
    const app = Alpine.$data(document.body);
    return app.selectedTicket?.id === id && (app.selectedTicket.source || 'primary') === folder && !app.detailLoading;
  }, { id, folder });
}
