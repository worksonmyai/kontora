import assert from 'node:assert/strict';
import test from 'node:test';
import * as yaml from '../static/vendor/yaml@2.9.1/yaml.mjs';
import { deferred, settingsFixture, settingsNotificationMergeCases, settingsProjectsFixture, settingsState } from './settings_fixtures.mjs';

const projectID = (state, name) => state.settingsProjectIDs().find(id => state.settingsProjectRow(id).name === name);
const projectRow = (state, name) => state.settingsProjectRow(projectID(state, name));

for (const [label, raw, path] of [
  ['an absolute path', 'web: { token: { file: /run/kontora-token } } # keep reference\n', '/run/kontora-token'],
  ['a home-relative path', "web: { token: { file: '~/.config/kontora/token' } } # keep reference\n", '~/.config/kontora/token'],
  ['an aliased token mapping', `<<: { web: { token: &credential { file: /run/kontora-token } } }
web: { token: *credential } # keep reference
`, '/run/kontora-token'],
  ['an aliased file path', `environment: { TOKEN_FILE: &file ~/kontora-token }
web: { token: { file: *file } } # keep reference
`, '~/kontora-token'],
  ['an aliased web mapping', `<<: { web: &listener { token: { file: /run/kontora-token } } }
web: *listener # keep reference
`, '/run/kontora-token'],
  ['a token inherited through a web merge', `web:
  <<: { token: { file: ~/kontora-token } } # keep reference
`, '~/kontora-token'],
  ['a web mapping inherited through a root merge', `<<: [{ web: { token: { file: /run/kontora-token } } }, { web: { token: ignored } }] # keep reference
`, '/run/kontora-token'],
]) {
  test(`Settings shows and preserves ${label} for web.token`, async () => {
    const state = await settingsState(raw);
    assert.equal(state.settingsConfig.web.tokenFile, path);
    assert.equal(state.settingsConfig.web.token, '');
    const field = state.settingsFieldCatalogue().find(field => field.configKey === 'web.token');
    assert.equal(field.readonly, true);
    assert.equal(field.label, 'Access token file');
    assert.equal(state.settingsSectionSummary('web'), '127.0.0.1:8080 · Token file configured');
    assert.equal(state.settingsDirty(), false);

    state.settingsConfig.general.branch_prefix = 'test';
    const saved = await state._settingsWrite();
    const config = yaml.parse(saved, { merge: true });
    assert.equal(config.branch_prefix, 'test');
    assert.deepEqual(config.web.token, { file: path });
    assert.match(saved, /# keep reference/);
    for (const alias of raw.matchAll(/\*\w+/g)) assert.ok(saved.includes(alias[0]));
    if (!yaml.parseDocument(raw, { merge: true }).has('web')) {
      assert.equal(yaml.parseDocument(saved, { merge: true }).has('web'), false);
    }
    await state._settingsRebase(saved);
    assert.equal(state.settingsConfig.web.tokenFile, path);
    assert.equal(state.settingsDirty(), false);
  });
}

for (const [label, raw] of [
  ['root', '! <<: { web: { token: { file: /run/kontora-token } } }\n'],
  ['web', 'web: { ! <<: { token: { file: /run/kontora-token } } }\n'],
]) {
  test(`Settings shows but cannot safely rewrite a plain ! merge at ${label}`, async () => {
    let puts = 0;
    const state = await settingsState(raw, { fetch: async (_url, options) => {
      if (options?.method === 'PUT') puts++;
      return { ok: true, json: async () => ({ content: raw }) };
    } });
    assert.equal(state.settingsConfig.web.tokenFile, '/run/kontora-token');
    assert.equal(state.settingsFieldCatalogue().find(field => field.configKey === 'web.token').readonly, true);
    state.settingsConfig.general.branch_prefix = 'test';
    assert.equal(await state.saveSettings(), false);
    assert.equal(puts, 0);
    assert.match(state.settingsErrors[0], /Saving would change a YAML merge key/);
  });
}

for (const token of ['<<', 'tagged-token']) {
  test(`Settings uses the text of the merge-tagged token ${token}`, async () => {
    const state = await settingsState(`web: { token: !!merge ${token} }\n`);
    assert.equal(state.settingsConfig.web.token, token);
    assert.equal(state.settingsConfig.web.tokenFile, null);
    assert.equal(state.settingsSectionSummary('web'), '127.0.0.1:8080 · YAML token set');
    state.settingsConfig.web.token = 'new-token';
    await state._settingsRebase(await state._settingsWrite());
    assert.equal(state.settingsConfig.web.token, 'new-token');
  });
}

test('Settings keeps a literal web token editable when it overrides a merged file reference', async () => {
  const state = await settingsState('web: { <<: { token: { file: /run/kontora-token } }, token: local-token }\n');
  assert.equal(state.settingsConfig.web.token, 'local-token');
  assert.equal(state.settingsConfig.web.tokenFile, null);
  assert.equal(state.settingsFieldCatalogue().find(field => field.configKey === 'web.token').readonly, false);
  state.settingsConfig.web.token = 'new-token';
  assert.equal(yaml.parse(await state._settingsWrite(), { merge: true }).web.token, 'new-token');
});

test('Settings can edit a listener with an inherited token without changing the reference', async () => {
  const state = await settingsState('web: { <<: { token: { file: /run/kontora-token } }, port: 8080 }\n');
  state.settingsConfig.web.host = '0.0.0.0';
  state.settingsConfig.web.port = '9090';
  assert.equal(state.settingsSectionSummary('web'), '0.0.0.0:9090 · Token file configured');
  assert.equal(state.settingsWebExposure().tone, 'warn');
  assert.deepEqual(yaml.parse(await state._settingsWrite(), { merge: true }).web, {
    host: '0.0.0.0', port: 9090, token: { file: '/run/kontora-token' },
  });
});

for (const [label, raw, hosts, tone] of [
  ['loopback addresses', 'web: { listen_hosts: [127.0.0.2, 0:0:0:0:0:0:0:1] }\n', ['127.0.0.2', '0:0:0:0:0:0:0:1'], 'ok'],
  ['a mixed list inherited at the root', '<<: { web: { listen_hosts: [::1, 2001:db8::1] } }\n', ['::1', '2001:db8::1'], 'err'],
  ['an explicit list before a merge', 'web: { listen_hosts: [192.0.2.10], <<: { listen_hosts: [::1] } }\n', ['192.0.2.10'], 'err'],
  ['an empty list', 'web: { listen_hosts: [] }\n', [], 'warn'],
]) {
  test(`Settings previews ${label} without a single listener URL`, async () => {
    const state = await settingsState(raw);
    assert.deepEqual(Array.from(state.settingsConfig.web.listenHosts), hosts);
    assert.equal(state.settingsWebExposure().tone, tone);
    const listener = state.settingsWebListener();
    assert.equal(listener.bind, '');
    assert.equal(listener.url, '');
    assert.equal(listener.wildcard, false);
    assert.match(state.settingsSectionSummary('web'), new RegExp(`^${hosts.length} configured address`));
    const fields = state.settingsFieldCatalogue();
    assert.equal(fields.find(field => field.configKey === 'web.listen_hosts').readonly, true);
    assert.equal(fields.some(field => field.configKey === 'web.host'), false);
    state.settingsWebHostPreset('all');
    assert.equal(state.settingsDirty(), false);
  });
}

test('Settings keeps the single-host listener when null masks a merged list', async () => {
  const state = await settingsState('web: { <<: { listen_hosts: [::1] }, listen_hosts: null, host: 127.0.0.2 }\n');
  assert.equal(state.settingsConfig.web.listenHosts, null);
  assert.equal(state.settingsWebListener().url, 'http://127.0.0.2:8080');
  assert.equal(state.settingsFieldCatalogue().some(field => field.configKey === 'web.listen_hosts'), false);
});

test('Settings saves a port and an unrelated field without changing merged listen_hosts', async () => {
  const raw = `<<: { web: { listen_hosts: &addresses [127.0.0.2, '::1'] } }
web:
  <<: [{ listen_hosts: *addresses }, { listen_hosts: [192.0.2.10] }] # keep address inheritance
  port: 8080
`;
  let content;
  const state = await settingsState(raw, { fetch: async (_url, options) => {
    if (!options) return { ok: true, json: async () => ({ content: raw }) };
    const body = JSON.parse(options.body);
    assert.equal(body.expected_content, raw);
    content = body.content;
    return { status: 204 };
  } });
  const hosts = ['127.0.0.2', '::1'];
  assert.deepEqual(Array.from(state.settingsConfig.web.listenHosts), hosts);
  state.settingsConfig.web.port = '9090';
  state.settingsConfig.general.branch_prefix = 'test';
  assert.deepEqual(Array.from(state.settingsChangedPaths()), ['branch_prefix', 'web.port']);
  assert.equal(await state.saveSettings(), true);
  assert.match(content, /# keep address inheritance/);
  assert.match(content, /listen_hosts: &addresses/);
  assert.match(content, /listen_hosts: \*addresses/);
  const saved = yaml.parse(content, { merge: true });
  assert.deepEqual(saved.web, { listen_hosts: hosts, port: 9090 });
  assert.equal(saved.branch_prefix, 'test');
  assert.deepEqual(Array.from(state.settingsConfig.web.listenHosts), hosts);
  assert.equal(state.settingsSavedRestart, true);
  assert.equal(state.settingsDirty(), false);
});

for (const [label, raw, edit, error = /changes the web\.token file reference/] of [
  ['hide an inherited web mapping', '<<: { web: { token: { file: /run/kontora-token } } }\n', state => { state.settingsConfig.web.port = '9090'; }],
  ['change an aliased file path', 'environment: { TOKEN_FILE: &file ~/kontora-token }\nweb: { token: { file: *file } }\n', state => { state.settingsConfig.environment.TOKEN_FILE = '/different-token'; }],
  ['hide a root-merged listener list', '<<: { web: { listen_hosts: [::1] } }\n', state => { state.settingsConfig.web.port = '9090'; }, /changes web\.listen_hosts/],
  ['change an aliased listener address', 'environment: { ADDRESS: &address 127.0.0.2 }\nweb: { listen_hosts: [*address, ::1] }\n', state => { state.settingsConfig.environment.ADDRESS = '192.0.2.10'; }, /changes web\.listen_hosts/],
]) {
  test(`Settings refuses a save that would ${label}`, async () => {
    let puts = 0;
    const state = await settingsState(raw, { fetch: async (_url, options) => {
      if (options?.method === 'PUT') puts++;
      return { ok: true, json: async () => ({ content: raw }) };
    } });
    edit(state);
    assert.equal(await state.saveSettings(), false);
    assert.equal(puts, 0);
    assert.match(state.settingsErrors[0], error);
    assert.equal(state.settingsDirty(), true);
  });
}

test('projects keep stable draft identities across rename and other edits', async () => {
  let raw = settingsProjectsFixture;
  const confirms = [];
  let confirm = false;
  const state = await settingsState(raw, { window: { confirm(message) { confirms.push(message); return confirm; } }, fetch: async (_url, options) => {
    if (!options) return { ok: true, json: async () => ({ content: raw }) };
    const body = JSON.parse(options.body);
    assert.equal(body.expected_content, raw);
    raw = body.content;
    return { status: 204 };
  } });
  const id = projectID(state, 'tools.mobile');
  const row = state.settingsProjectRow(id);
  row.name = 'tools."desktop"';
  row.path = '/new-tools';
  row['branch_naming.mode'] = 'off';
  assert.deepEqual(Array.from(state.settingsChangedPaths()), ['branch_naming.mode', 'name', 'path'].map(key => `projects[${JSON.stringify(row.name)}].${key}`));
  const nameDiff = state.settingsDiffHunks().find(hunk => hunk.path.endsWith('.name'));
  assert.deepEqual(Array.from(nameDiff.lines, line => JSON.parse(line.text)), ['tools.mobile', 'tools."desktop"']);
  assert.equal(state.settingsRemoveProject(id), false);
  assert.match(confirms[0], /from the draft\? Nothing is saved yet\. Applying the removal also removes this project’s lifecycle hooks/);
  state.settingsAddProject();
  const added = state.settingsOpenProject;
  Object.assign(state.settingsConfig.projects[added], { name: '<<', path: '/other', pipeline: ' build ', agent: ' worker ' });
  confirm = true;
  assert.equal(state.settingsRemoveProject(projectID(state, 'auxiliary')), true);
  assert.ok(state.settingsDiffHunks().find(h => h.path === 'projects["auxiliary"]').lines.some(line => line.kind === 'del' && line.text.includes('/auxiliary')));
  assert.equal(await state.saveSettings(), true);
  const applied = yaml.parse(raw, { merge: true }).projects;
  const original = yaml.parse(settingsProjectsFixture).projects['tools.mobile'];
  assert.deepEqual(applied, {
    'tools."desktop"': { ...original, path: '/new-tools', branch_naming: { mode: 'off' } },
    '<<': { path: '/other', pipeline: ' build ', agent: ' worker ' },
  });
  for (const comment of ['config', 'project', 'path', 'hook']) assert.match(raw, new RegExp(`# keep ${comment} comment`));
  assert.equal(state.settingsDirty(), false);
  const reopened = await settingsState(raw);
  assert.equal(projectRow(reopened, 'tools."desktop"').hasHooks, true);
  assert.equal(projectRow(reopened, '<<').agent, ' worker ');
});

test('project overrides round-trip separately from inheritance', async () => {
  const state = await settingsState(settingsProjectsFixture);
  let id = projectID(state, 'tools.mobile');
  const row = state.settingsProjectRow(id);
  const refs = ['pipeline', 'epic_child_pipeline', 'agent'];
  for (const key of refs) row[key] = '';
  Object.assign(row, { prefix: 'api', branch_prefix: 'feature', 'branch_naming.mode': '' });
  state.settingsProjectPickListMode(id, 'notify', 'disabled');
  state.settingsProjectPickListMode(id, 'notify_channels', 'disabled');
  const content = await state._settingsWrite();
  const saved = yaml.parse(content).projects['tools.mobile'];
  for (const key of refs) assert.equal(Object.hasOwn(saved, key), false, key);
  assert.equal(saved.prefix, 'api');
  assert.equal(saved.branch_prefix, 'feature');
  assert.equal(Object.hasOwn(saved.branch_naming, 'mode'), false);
  assert.deepEqual(saved.notify, []);
  assert.deepEqual(saved.notify_channels, ['none']);
  await state._settingsRebase(content);
  id = projectID(state, 'tools.mobile');
  for (const key of ['notify', 'notify_channels']) {
    assert.equal(state.settingsProjectListMode(id, key), 'disabled');
    state.settingsProjectPickListMode(id, key, 'inherit');
  }
  const cleared = yaml.parse(await state._settingsWrite()).projects['tools.mobile'];
  for (const key of ['notify', 'notify_channels']) assert.equal(Object.hasOwn(cleared, key), false, key);
});

test('project edits retain list comments and can clear a direct alias without changing its anchor', async () => {
  const raw = `agents: { ' worker ': { binary: pi } }
assistant: { agent: &worker ' worker ' }
projects:
  repo:
    path: /repo
    agent: *worker
    notify:
      - done # keep when adding a status
`;
  const state = await settingsState(raw);
  projectRow(state, 'repo').agent = '';
  state.settingsProjectToggleList(projectID(state, 'repo'), 'notify', 'waiting');
  const saved = await state._settingsWrite();
  assert.match(saved, /agent: &worker ' worker '/);
  assert.match(saved, /done # keep when adding a status/);
  assert.deepEqual(yaml.parse(saved).projects.repo, { path: '/repo', notify: ['done', 'waiting'] });
});

for (const [literal, lookalike] of [['True', 'true'], ['1.0', '1']]) {
  test(`project edits use the exact key ${literal}`, async () => {
    const raw = `projects:\n  ${JSON.stringify(lookalike)}: { path: /first }\n  ${literal}: { path: /second }\n`;
    const state = await settingsState(raw);
    assert.equal(projectRow(state, lookalike).path, '/first');
    assert.equal(projectRow(state, literal).path, '/second');
    projectRow(state, literal).path = '/changed';
    const saved = await state._settingsWrite();
    assert.ok(saved.includes(`${literal}: { path: /changed }`));
    assert.ok(saved.includes(`${JSON.stringify(lookalike)}: { path: /first }`));
    projectRow(state, literal).name = '<<';
    const renamed = await state._settingsWrite();
    assert.deepEqual(yaml.parse(renamed, { merge: true }).projects, { [lookalike]: { path: '/first' }, '<<': { path: '/changed' } });
    await state._settingsRebase(renamed);
    projectRow(state, '<<').path = '/again';
    assert.deepEqual(yaml.parse(await state._settingsWrite(), { merge: true }).projects['<<'], { path: '/again' });
  });
}

test('project destinations retain exact scalars, aliases and comments when adding a channel', async () => {
  const raw = `agents: { True: { binary: pi } }
default_agent: True
notifications:
  channels:
    1.0: { type: webhook, url: 'https://example.test/decimal' }
    '1': { type: webhook, url: 'https://example.test/integer' }
    True: { type: webhook, url: 'https://example.test/true' }
  default: [&integer '1']
projects:
  repo:
    path: /repo
    agent: True
    notify_channels:
      - 1.0 # decimal
      - *integer # alias
`;
  const state = await settingsState(raw);
  const id = projectID(state, 'repo');
  assert.deepEqual([...state.settingsProjectListChoices(id, 'notify_channels')], ['1', '1.0', 'True']);
  state.settingsProjectToggleList(id, 'notify_channels', 'True');
  assert.deepEqual([...state.settingsClientErrors()], []);
  const saved = await state._settingsWrite();
  assert.match(saved, /- 1\.0 # decimal\n\s+- \*integer # alias/);
  const reopened = await settingsState(saved);
  assert.deepEqual([...projectRow(reopened, 'repo').notify_channels], ['1.0', '1', 'True']);
});

test('project draft IDs stay independent of row names after rebase', async () => {
  const state = await settingsState('projects: {}\n');
  state.settingsAddProject();
  const row = state.settingsProjectRow(state.settingsOpenProject);
  Object.assign(row, { name: '__v_isReactive', path: '/repo' });
  await state._settingsRebase(await state._settingsWrite());
  assert.notEqual(state.settingsOpenProject, row.name);
  assert.equal(state.settingsProjectRow(state.settingsOpenProject).name, row.name);
  assert.deepEqual([...state.settingsClientIssues()], []);
});

test('valid null list items and empty destination overrides survive unrelated edits', async () => {
  const text = 'projects:\n  repo:\n    path: /repo\n    notify: [done, null]\n    notify_channels: [] # inherit\n';
  const state = await settingsState(text);
  const id = projectID(state, 'repo');
  assert.deepEqual([...state.settingsProjectRow(id).notify], ['done']);
  state.settingsProjectPickListMode(id, 'notify_channels', 'inherit');
  assert.equal(state.settingsDirty(), false);
  state.settingsConfig.general.branch_prefix = 'test';
  assert.deepEqual([...state.settingsClientErrors()], []);
  assert.match(await state._settingsWrite(), /notify: \[ done, null \]\n\s+notify_channels: \[\] # inherit/);
});

test('project review distinguishes deleting a dotted name from changing a field', async () => {
  const state = await settingsState('projects: { api: {path: /api}, api.path: {path: /other} }');
  delete state.settingsConfig.projects[projectID(state, 'api.path')];
  projectRow(state, 'api').path = '/changed';
  assert.deepEqual([...state.settingsDiffHunks()].map(hunk => hunk.path), ['projects["api"]' + '.path', 'projects["api.path"]'].sort((a, b) => a.localeCompare(b)));
});

test('project issues link to exact draft fields and block writes', async () => {
  let requests = 0;
  const state = await settingsState(settingsProjectsFixture, { fetch: async () => { requests++; } });
  const id = projectID(state, 'tools.mobile');
  const row = state.settingsProjectRow(id);
  state.settingsConfig.statuses = ['none'];
  delete state.settingsConfig.notifications.channels.ops;
  row.agent = 'worker';
  row.path = '   ';
  row.prefix = 'not-valid';
  row.name = 'auxiliary';
  state.settingsAddProject();
  const added = state.settingsOpenProject;
  const issues = state.settingsClientIssues();
  for (const field of ['name', 'path', 'prefix', 'notify', 'notify_channels', 'agent', 'new-name']) {
    const key = state.settingsProjectKey(field === 'new-name' ? added : id, field === 'new-name' ? 'name' : field);
    assert.ok(issues.some(issue => issue.id === state.settingsFieldIdentity(key) && issue.blocking), field);
    assert.ok(state.settingsFieldCatalogue().some(entry => entry.id === state.settingsFieldIdentity(key)), field);
  }
  assert.ok(!state.settingsProjectListChoices(id, 'notify').includes('none'));
  assert.ok(state.settingsProjectChoices(id, { key: 'agent', choices: 'agents' }).includes('worker'));
  assert.equal(await state.saveSettings(), false);
  assert.equal(requests, 0);
  state.discardSettings();
  assert.equal(state.settingsDirty(), false);
});

for (const [label, raw, edit, reason] of [
  ['an inherited project', 'projects: { <<: { repo: { path: /repo } } }\n', (state, row) => { row.path = '/changed'; }, /project "repo" is inherited through a YAML merge/],
  ['an entry declared with an alias', 'projects: { original: &entry { path: /repo }, repo: *entry }\n', (state, row) => { row.path = '/changed'; }, /project "repo" is declared with a YAML alias at line 1, column \d+/],
  ['deletion exposing a merged project', 'projects: { <<: { repo: { path: /other } }, repo: { path: /repo } }\n', state => { delete state.settingsConfig.projects[projectID(state, 'repo')]; }, /changes project "repo" through a YAML merge or alias/],
  ['clearing a merged field', 'projects: { repo: { path: /repo, <<: { notify: [waiting] }, notify: [done] } }\n', (state, row) => { row.notify = null; }, /project "repo" field notify through a YAML merge or alias/],
  ['an anchor inside a replaced list', 'projects: { repo: { path: /repo, notify: [&status done] } }\n', (state, row) => { row.notify = []; }, /project "repo" field notify: edit would remove YAML anchor &status at line 1, column \d+/],
  ['a mixed draft changing a shared anchor', 'environment: { ROOT: &path /repo }\nprojects: { repo: { path: *path } }\n', (state, row) => {
    state.settingsConfig.environment.ROOT = '/changed';
    row.prefix = 'work';
  }, /changes shared YAML anchor &path at line 1, column \d+/],
  ['an untouched hook command spelling', 'projects: { repo: { path: /repo, hooks: { stage_start: [{ run: 0xAB }] } } }\n', (state, row) => { row.path = '/changed'; }, /spelling of an untouched YAML value at line 1, column \d+/],
  ['a branch naming alias', 'branch_naming: &naming { mode: slug }\nprojects: { repo: { path: /repo, branch_naming: *naming } }\n', (state, row) => { row['branch_naming.mode'] = 'off'; }, /project "repo" field branch_naming is a YAML alias/],
]) {
  test(`project saves refuse ${label}`, async () => {
    let puts = 0;
    const state = await settingsState(raw, { fetch: async (_url, options) => {
      if (options?.method === 'PUT') puts++;
      return { ok: true, json: async () => ({ content: raw }) };
    } });
    edit(state, projectRow(state, 'repo'));
    assert.equal(await state.saveSettings(), false);
    assert.equal(puts, 0);
    assert.match(state.settingsErrors[0], /Edit the file directly/);
    assert.match(state.settingsErrors[0], reason);
    assert.equal(state.settingsDirty(), true);
  });
}

for (const value of ['""', 'null', 'kept']) {
  test(`removing baseline environment value ${value} survives save and reopen`, async () => {
    let raw = settingsFixture.replace('PRIVATE: never-search-this-value', `PRIVATE: never-search-this-value\n  EMPTY: ${value} # remove this entry`);
    const state = await settingsState(raw, { fetch: async (url, options) => {
      if (url === '/api/config') return { ok: true, json: async () => ({}) };
      if (!options) return { ok: true, json: async () => ({ content: raw }) };
      const body = JSON.parse(options.body);
      assert.equal(body.expected_content, raw);
      raw = body.content;
      return { status: 204 };
    } });
    state.settingsRemoveEnv('EMPTY');
    state.settingsConfig.general.branch_prefix = 'another-edit';
    assert.ok(state.settingsChangedPaths().includes('environment.EMPTY'));
    assert.equal(await state.saveSettings(), true);
    assert.equal(Object.hasOwn(yaml.parse(raw).environment, 'EMPTY'), false);
    assert.match(raw, /# Preserve this comment/);
    assert.equal(state.settingsDirty(), false);
    const reopened = await settingsState(raw);
    assert.equal(Object.hasOwn(reopened.settingsConfig.environment, 'EMPTY'), false);
  });
}

test('unfinished new blank environment rows remain unchanged and unwritten', async () => {
  const state = await settingsState();
  state.settingsNewEnvKey = 'UNFINISHED';
  state.settingsAddEnv();
  assert.equal(state.settingsDirty(), false);
  state.settingsConfig.general.branch_prefix = 'another-edit';
  assert.equal(state.settingsChangedPaths().includes('environment.UNFINISHED'), false);
  assert.equal(Object.hasOwn(yaml.parse(await state._settingsWrite()).environment, 'UNFINISHED'), false);
});

for (const boundary of ['headers', 'body']) {
  for (const older of ['_settingsRefreshConfigCache', 'refreshConfigCache']) {
    test(`Settings shares config request ordering: older ${older} at ${boundary}`, async () => {
      const gate = deferred(), entered = deferred();
      let reads = 0;
      const state = await settingsState(settingsFixture, { fetch: async url => {
        assert.equal(url, '/api/config');
        const first = ++reads === 1;
        if (first && boundary === 'headers') { entered.resolve(); await gate.promise; }
        return { ok: true, json: async () => {
          if (first && boundary === 'body') { entered.resolve(); await gate.promise; }
          return { custom_statuses: [first ? 'obsolete' : 'newer'] };
        } };
      } });
      state.configCache = { custom_statuses: ['initial'] };
      state.tickets = [{ id: 'keep', status: 'newer' }];
      const tickets = state.tickets;
      const pending = state[older]();
      await entered.promise;
      await state[older === 'refreshConfigCache' ? '_settingsRefreshConfigCache' : 'refreshConfigCache']();
      gate.resolve();
      await pending;
      assert.deepEqual([...state.configCache.custom_statuses], ['newer']);
      assert.equal(state.tickets, tickets);
      Object.assign(state, { _builtinColumns: [{ key: 'done', statuses: ['done'] }], _knownCustomStatuses: {},
        allBoardTickets: () => state.tickets, secondaryArchivedCount: () => 0, mobileColumn: () => null, setActiveColumn() {} });
      assert.ok(state._deriveColumns().some(column => column.key === 'newer'));
      assert.equal(state.columns.some(column => column.key === 'obsolete'), false);
    });
  }
}

for (const failure of ['http', 'network', 'decode']) {
  test(`confirmed save remains confirmed after cache ${failure} failure`, async () => {
    let raw = settingsFixture, puts = 0, refreshes = 0;
    const state = await settingsState(raw, { fetch: async (url, options) => {
      if (url === '/api/config') {
        refreshes++;
        if (failure === 'network') throw new Error('offline');
        return { ok: failure !== 'http', status: 503, json: async () => { throw new Error('bad JSON'); } };
      }
      if (!options) return { ok: true, json: async () => ({ content: raw }) };
      puts++;
      raw = JSON.parse(options.body).content;
      return { status: 204 };
    } });
    const cached = state.configCache = { custom_statuses: ['retained'] };
    state.settingsConfig.general.branch_prefix = 'confirmed';
    assert.equal(await state.saveSettings(), true);
    assert.equal(puts, 1);
    assert.equal(refreshes, 1);
    assert.equal(state.configCache, cached);
    assert.equal(state.settingsDirty(), false);
    assert.equal(state.settingsErrors.length, 0);
    assert.equal(state.settingsSavedAt, '12:00');
    assert.equal(state.settingsReloadWarning, '');
  });
}

for (const boundary of ['stale', 'yaml', 'put', 'rebase', 'cache']) {
  test(`save locks mutations throughout ${boundary}`, async () => {
    const wait = deferred();
    let entered;
    const ready = new Promise(resolve => { entered = resolve; });
    let puts = 0;
    const state = await settingsState(settingsFixture, { fetch: async (_url, options) => {
      if (!options) return { ok: true, json: async () => ({ content: settingsFixture }) };
      puts++;
      if (boundary === 'put') { entered(); await wait.promise; }
      return { status: 204 };
    } });
    state.settingsConfig.general.branch_prefix = 'submitted';
    const method = { stale: '_settingsStale', yaml: '_settingsWrite', rebase: '_settingsRebase', cache: '_settingsRefreshConfigCache' }[boundary];
    if (method) {
      const original = state[method].bind(state);
      state[method] = async (...args) => { entered(); await wait.promise; return original(...args); };
    }
    const save = state.saveSettings();
    await ready;
    assert.equal(state.settingsSaving, true);
    assert.equal(await state.saveSettings(), false);
    state.discardSettings();
    state.settingsNewEnvKey = 'LOCKED';
    state.settingsAddEnv();
    assert.equal(state.settingsConfig.general.branch_prefix, 'submitted');
    assert.equal(Object.hasOwn(state.settingsConfig.environment, 'LOCKED'), false);
    wait.resolve();
    assert.equal(await save, true);
    assert.equal(puts, 1);
    assert.equal(state.settingsSaving, false);
  });
}

test('submission snapshots determine YAML, expected content and restart metadata', async () => {
  const wait = deferred();
  const state = await settingsState(settingsFixture, { fetch: async (_url, options) => {
    if (!options) { await wait.promise; return { ok: true, json: async () => ({ content: settingsFixture }) }; }
    const sent = JSON.parse(options.body);
    assert.equal(sent.expected_content, settingsFixture);
    assert.match(sent.content, /branch_prefix: submitted/);
    assert.doesNotMatch(sent.content, /late/);
    return { status: 204 };
  } });
  state.settingsConfig.general.branch_prefix = 'submitted';
  const save = state.saveSettings();
  state.settingsConfig.general.branch_prefix = 'late';
  state.settingsConfig.web.host = 'late';
  wait.resolve();
  assert.equal(await save, true);
  assert.equal(state.settingsSavedRestart, false);
});

test('beforeunload listener protects pending saves and teardown invalidates reads', async () => {
  const listeners = new Map();
  const state = await settingsState(settingsFixture, { window: {
    addEventListener: (name, fn) => listeners.set(name, fn),
    removeEventListener: name => listeners.delete(name),
  } });
  state.setupSettingsLifecycle();
  state.setupSettingsLifecycle();
  let prevented = false;
  state.settingsSaving = true;
  listeners.get('beforeunload')({ preventDefault() { prevented = true; } });
  assert.equal(prevented, true);
  state.settingsGuard = true;
  state.settingsGuardKeepEditing();
  assert.equal(state.settingsGuard, true);
  const sequence = state._settingsRefreshSeq;
  state.destroySettingsLifecycle();
  assert.equal(listeners.size, 0);
  assert.ok(state._settingsRefreshSeq > sequence);
});

test('unfinished drafts protect leaving and block a write until added or cancelled', async () => {
  let requests = 0;
  const state = await settingsState(settingsFixture, { fetch: async () => { requests++; } });
  state.settingsNewStage = 'unfinished';
  assert.equal(state.settingsNeedsProtection(), true);
  assert.equal(await state.saveSettings(), false);
  assert.equal(requests, 0);
  state.discardSettings();
  assert.equal(state._settingsHasDrafts(), false);
});

for (const outcome of ['partial', 'uncertain', 'success']) {
  test(`save distinguishes ${outcome} confirmation`, async () => {
    let puts = 0;
    const state = await settingsState(settingsFixture, { fetch: async (_url, options) => {
      if (!options) return { ok: true, json: async () => ({ content: settingsFixture }) };
      puts++;
      if (outcome === 'uncertain') throw new Error('connection lost');
      return outcome === 'success' ? { status: 204 } : { status: 500, json: async () => ({ code: 'config_saved_reload_failed', error: 'config saved but reload failed: conflict' }) };
    } });
    state.settingsConfig.general.branch_prefix = 'new';
    assert.equal(await state.saveSettings(), outcome === 'success');
    assert.equal(state.settingsDirty(), outcome === 'uncertain');
    assert.equal(puts, 1);
    if (outcome === 'partial') assert.match(state.settingsReloadWarning, /reload failed/);
    if (outcome === 'uncertain') assert.match(state.settingsErrors.join(' '), /confirm/i);
  });
}

test('explicit retry applies only the persisted baseline and remains conditional', async () => {
  let raw = settingsFixture, puts = 0;
  const state = await settingsState(raw, { fetch: async (_url, options) => {
    if (!options) return { ok: true, json: async () => ({ content: raw }) };
    const body = JSON.parse(options.body);
    assert.equal(body.expected_content, raw);
    raw = body.content;
    puts++;
    return puts === 1 ? { status: 500, json: async () => ({ code: 'config_saved_reload_failed', error: 'saved but reload failed' }) } : { status: 204 };
  } });
  state.settingsConfig.general.branch_prefix = 'persisted';
  assert.equal(await state.saveSettings(), false);
  state.settingsConfig.general.branch_prefix = 'new draft';
  assert.equal(await state.settingsRetryApply(), false);
  assert.equal(puts, 1);
  state.discardSettings();
  assert.match(state.settingsReloadWarning, /reload failed/);
  assert.equal(await state.settingsRetryApply(), true);
  assert.equal(puts, 2);
  assert.equal(state.settingsReloadWarning, '');
  assert.equal(state.settingsConfig.general.branch_prefix, 'persisted');
});

test('partial Save & Leave cannot repeat the write without explicit retry', async () => {
  let raw = settingsFixture, puts = 0, navigations = 0;
  const state = await settingsState(raw, { fetch: async (_url, options) => {
    if (!options) return { ok: true, json: async () => ({ content: raw }) };
    raw = JSON.parse(options.body).content;
    puts++;
    return puts === 1 ? { status: 500, json: async () => ({ code: 'config_saved_reload_failed', error: 'saved but reload failed' }) } : { status: 204 };
  } });
  state._resumeSettingsDestination = () => { navigations++; };
  state.settingsGuard = true;
  state.settingsGuardTarget = { view: 'archive' };
  state.settingsConfig.general.branch_prefix = 'persisted';
  await state.settingsGuardSave();
  assert.equal(state.settingsGuard, true);
  assert.equal(state.settingsDirty(), false);
  assert.equal(puts, 1);
  await state.settingsGuardSave();
  assert.equal(puts, 1);
  assert.equal(navigations, 0);
  assert.equal(await state.settingsRetryApply(), true);
  assert.equal(puts, 2);
  assert.equal(state.settingsReloadWarning, '');
});

test('exact integers survive load, changed-node write and rebase', async () => {
  const text = '# keep\nmax_concurrent_agents: 9007199254740993\nextra: &n 9007199254740995\nother: *n\n';
  const state = await settingsState(text);
  assert.equal(state.settingsConfig.general.max_concurrent_agents, '9007199254740993');
  state.settingsConfig.general.max_concurrent_agents = '9007199254740997';
  const written = await state._settingsWrite();
  assert.match(written, /max_concurrent_agents: 9007199254740997/);
  assert.match(written, /extra: &n 9007199254740995/);
  assert.match(written, /other: \*n/);
  await state._settingsRebase(written);
  assert.equal(state.settingsConfig.general.max_concurrent_agents, '9007199254740997');
});

for (const raw of ['010', '-010', '+010', '!!int "010"', "!!int '010'", '!!int "-010"', '!!int "+010"']) {
  test(`legacy numeric ${raw} refuses serialization without changing raw text`, async () => {
    const text = `max_concurrent_agents: ${raw}\n`;
    let puts = 0;
    const state = await settingsState(text, { fetch: async (_url, options) => {
      if (options?.method === 'PUT') puts++;
      return { ok: true, json: async () => ({ content: text }) };
    } });
    state.settingsConfig.general.branch_prefix = 'new';
    await assert.rejects(state._settingsWrite(), /edit.*file|file.*direct/i);
    assert.equal(await state.saveSettings(), false);
    assert.equal(puts, 0);
    assert.equal(state._settingsRawText, text);
  });
}

for (const action of ['discard', 'stale save']) {
  test(`${action} clears loading when invalidating a background read`, async () => {
    const wait = deferred();
    const state = await settingsState(settingsFixture, { fetch: async () => {
      await wait.promise;
      return { ok: true, json: async () => ({ content: settingsFixture }) };
    } });
    const refresh = state._settingsRefreshForm();
    assert.equal(state.settingsLoading, true);
    state.settingsConfig.general.branch_prefix = 'edited';
    if (action === 'discard') state.discardSettings();
    else {
      state._settingsStale = async () => true;
      assert.equal(await state.saveSettings(), false);
    }
    assert.equal(state.settingsLoading, false);
    wait.resolve();
    await refresh;
    assert.equal(state.settingsLoading, false);
  });
}

test('legacy built-in custom status has one catalogue identity without rewriting YAML', async () => {
  const text = 'statuses: [human_review, needs_review]\n';
  const state = await settingsState(text);
  const fields = state.settingsFieldCatalogue();
  assert.equal(new Set(fields.map(f => f.id)).size, fields.length);
  state.settingsQuery = 'human_review';
  assert.equal(state.settingsSearchResults().length, 1);
  assert.equal(state.settingsConfig.statuses.includes('human_review'), false);
  state.settingsConfig.general.branch_prefix = 'edited';
  assert.match(await state._settingsWrite(), /statuses: \[\s*human_review, needs_review\s*\]/);
});

test('summary overrides keep setting labels and help while agent fields use their own context', async () => {
  const state = await settingsState('summary_model: { worker: model }\nsummary_effort: { worker: high }\nassistant: { agent: worker }\nprojects: { repo: { path: /repo, agent: worker } }\npipelines: { work: [{ stage: code, agent: worker }] }\n');
  state.settingsQuery = 'worker';
  const summaries = state.settingsSearchResults().filter(f => f.entity === 'worker');
  assert.deepEqual(Array.from(summaries, f => f.label), ['Final summary model', 'Final summary effort']);
  assert.ok(summaries.every(f => f.help && f.entity === 'worker'));
  for (const field of state.settingsFieldCatalogue().filter(f => f.key.at(-1) === 'agent')) {
    assert.equal(field.label, field.section === 'assistant' ? 'Chat agent' : 'Agent');
  }
});

for (const supersede of ['new navigation', 'leave guard']) {
  test(`pending field reveal cannot focus after ${supersede}`, async () => {
    const wait = deferred();
    let lookups = 0;
    const state = await settingsState(settingsFixture, { document: {
      getElementById() { lookups++; return null; },
    } });
    state.$nextTick = fn => wait.promise.then(fn);
    state.settingsConfig.general.max_concurrent_agents = '4';
    const reveal = state.settingsRevealField(state.settingsFieldIdentity(['max_concurrent_agents']), false);
    if (supersede === 'new navigation') ++state._navigationSeq;
    else assert.equal(await state.gotoView('board'), false);
    wait.resolve();
    await reveal;
    assert.equal(lookups, 0);
  });
}

for (const outcome of ['visible', 'new navigation', 'leave guard', 'destroyed', 'still hidden']) {
  test(`field reveal waits for Alpine visibility and checks ownership: ${outcome}`, async () => {
    const frames = [], focused = [], scrolled = [];
    let visible = false;
    const target = {
      getClientRects: () => visible ? [{}] : [],
      focus: () => focused.push(true), scrollIntoView: () => scrolled.push(true),
    };
    const state = await settingsState(settingsFixture, {
      document: { getElementById: () => target },
      requestAnimationFrame: callback => frames.push(callback),
    });
    const reveal = state.settingsRevealField(state.settingsFieldIdentity(['max_concurrent_agents']), false);
    for (let n = 0; n < 8; n++) await Promise.resolve();
    assert.equal(frames.length, 1);
    assert.deepEqual(focused, []);
    frames.shift()();
    assert.equal(frames.length, 1);
    visible = outcome !== 'still hidden';
    if (outcome === 'new navigation') ++state._navigationSeq;
    if (outcome === 'leave guard') state.settingsGuard = true;
    if (outcome === 'destroyed') state._appDestroyed = true;
    frames.shift()();
    await reveal;
    assert.deepEqual(focused, outcome === 'visible' ? [true] : []);
    assert.deepEqual(scrolled, focused);
  });
}

test('companion diagnostics accept its visible target and segmented identity', async () => {
  const state = await settingsState();
  state.settingsConfig.assistant.companion.name = 'a'.repeat(65);
  const message = state.settingsFieldIssue(state.settingsFieldIdentity(['assistant', 'companion', 'name']));
  assert.match(message, /1-64/);
  assert.equal(state.settingsFieldIssue('companion-name'), message);
});

for (const [key, getValue] of [
  [['max_concurrent_agents'], state => state.settingsConfig.general],
  [['max_concurrent_epic_supervisors'], state => state.settingsConfig.general],
  [['web', 'port'], state => state.settingsConfig.web],
  [['notifications', 'attempts'], state => state.settingsConfig.notifications],
]) {
  test(`integer syntax advisory for ${key.join('.')}`, async () => {
    const state = await settingsState();
    const target = getValue(state);
    target[key.at(-1)] = 'abc';
    const issue = state.settingsClientIssues().find(i => i.key.join('.') === key.join('.'));
    assert.equal(issue?.blocking, false);
    assert.match(state.settingsFieldIssue(state.settingsFieldIdentity(key)), /integer/i);
    for (const value of ['', '0', '-1', '+3', '9007199254740993']) {
      target[key.at(-1)] = value;
      assert.equal(state.settingsClientIssues().some(i => !i.blocking && i.key.join('.') === key.join('.')), false);
    }
  });
}

test('catalogue identities are unique and search never includes private values', async () => {
  const state = await settingsState();
  const fields = state.settingsFieldCatalogue();
  assert.equal(new Set(fields.map(f => f.id)).size, fields.length);
  for (const field of fields) {
    for (const query of [field.label, field.configKey].filter(Boolean)) {
      state.settingsQuery = query;
      assert.ok(state.settingsSearchResults().some(result => result.id === field.id), field.id + ' / ' + query);
    }
  }
  assert.notEqual(state.settingsFieldID(['a.b', 'c']), state.settingsFieldID(['a', 'b.c']));
  for (const query of ['never-search-this-value', 'never-search-this-header', 'Keep this prompt private']) {
    state.settingsQuery = query;
    assert.equal(state.settingsSearchResults().length, 0);
  }
  state.settingsQuery = 'timeout';
  assert.ok(state.settingsSearchResults().some(f => f.section === 'stages' && f.entity === 'implement'));
  assert.ok(state.settingsSearchResults().some(f => f.section === 'assistant'));
});

test('diagnostics contain trusted field identities instead of parsing error strings', async () => {
  const state = await settingsState();
  state.settingsConfig.agents.claude.binary = '';
  const issue = state.settingsClientIssues().find(i => i.key.join('.') === 'agents.claude.binary');
  assert.ok(issue?.blocking);
  assert.ok(state.settingsFieldCatalogue().some(f => f.id === issue.field));
});

for (const [raw, mode, statuses] of [
  ['', 'unset', null],
  ['  default_statuses: null\n', 'unset', null],
  ['  default_statuses: []\n', 'off', []],
  ['  default_statuses: [waiting, human_review, paused]\n', 'needs', ['waiting', 'human_review', 'paused']],
  ['  default_statuses: [human_review, done]\n', 'done', ['human_review', 'done']],
  ['  default_statuses: [qa, waiting]\n', 'custom', ['qa', 'waiting']],
]) {
  test(`global notification statuses hydrate as ${mode}: ${raw.trim() || 'missing'}`, async () => {
    const text = `statuses: [qa]\nnotifications:\n${raw}  all_changes: true\n`;
    const state = await settingsState(text);
    assert.equal(state.settingsNotifStatusMode(), mode);
    assert.equal(state.settingsNotifStatusesOpen, mode === 'custom');
    assert.deepEqual(state.settingsConfig.notifications.default_statuses == null ? null
      : Array.from(state.settingsConfig.notifications.default_statuses), statuses);
    assert.equal(state.settingsDirty(), false);
    state.settingsConfig.general.branch_prefix = 'edited';
    const written = await state._settingsWrite();
    const doc = yaml.parseDocument(written);
    const key = ['notifications', 'default_statuses'];
    assert.equal(doc.hasIn(key), !!raw);
    if (raw) {
      assert.equal(doc.getIn(key, true).toString(), state._settingsDoc.getIn(key, true).toString());
      assert.deepEqual(doc.toJS().notifications.default_statuses, statuses);
    } else assert.match(state.settingsNotifStatusesEcho(), /Unset/);
  });
}

for (const [name, text, statuses] of settingsNotificationMergeCases) {
  test(`global notification statuses resolve ${name} without rewriting YAML`, async () => {
    const state = await settingsState(text);
    const selected = () => state.settingsConfig.notifications.default_statuses == null
      ? null : Array.from(state.settingsConfig.notifications.default_statuses);
    assert.deepEqual(selected(), statuses);
    assert.equal(state.settingsNotifStatusMode() === 'unset', statuses === null);
    assert.equal(state.settingsDirty(), false);
    state.settingsConfig.general.branch_prefix = 'edited';
    assert.deepEqual(Array.from(state.settingsChangedPaths()), ['branch_prefix']);
    const written = await state._settingsWrite();
    const after = yaml.parseDocument(written);
    after.delete('branch_prefix');
    assert.equal(String(after), String(yaml.parseDocument(text)));
    assert.deepEqual(yaml.parse(written, { merge: true }).notifications.default_statuses, statuses);
    await state._settingsRebase(written);
    assert.deepEqual(selected(), statuses);
    assert.equal(state.settingsDirty(), false);
  });

  for (const mode of ['needs', 'off']) {
    test(`global notification ${mode} edit overrides ${name} without changing merge sources`, async () => {
      const state = await settingsState(text);
      const before = yaml.parseDocument(text);
      state.settingsNotifPickStatusMode(mode);
      const expected = Array.from(state.settingsConfig.notifications.default_statuses);
      const written = await state._settingsWrite();
      const after = yaml.parseDocument(written);
      assert.deepEqual(yaml.parse(written, { merge: true }).notifications.default_statuses, expected);
      if (state.settingsDirty()) {
        assert.deepEqual(after.getIn(['notifications', 'default_statuses'], true).toJSON(), expected);
      }
      after.deleteIn(['notifications', 'default_statuses']);
      before.deleteIn(['notifications', 'default_statuses']);
      assert.equal(String(after), String(before));
      await state._settingsRebase(written);
      assert.equal(state.settingsNotifStatusMode(), mode);
      assert.equal(state.settingsDirty(), false);
    });
  }
}

test('saving a delivery edit retains merged status defaults through rebase and reopen', async () => {
  let raw = 'notifications: { <<: { default_statuses: [done] }, enabled: true }\n';
  let puts = 0;
  const state = await settingsState(raw, { fetch: async (_url, options) => {
    if (!options) return { ok: true, json: async () => ({ content: raw }) };
    const body = JSON.parse(options.body);
    assert.equal(body.expected_content, raw);
    raw = body.content;
    puts++;
    return { status: 204 };
  } });
  state.settingsConfig.notifications.enabled = false;
  assert.deepEqual(Array.from(state.settingsChangedPaths()), ['notifications.enabled']);
  assert.equal(await state.saveSettings(), true);
  assert.equal(puts, 1);
  assert.deepEqual(Array.from(state.settingsConfig.notifications.default_statuses), ['done']);
  assert.equal(state.settingsDirty(), false);
  assert.equal(yaml.parseDocument(raw).hasIn(['notifications', 'default_statuses']), false);
  const reopened = await settingsState(raw);
  assert.deepEqual(Array.from(reopened.settingsConfig.notifications.default_statuses), ['done']);
});

test('status edits still refuse to strand aliases to an explicitly anchored sequence', async () => {
  const text = 'notifications: { <<: { enabled: true }, default_statuses: &choice [done] }\nprojects: { repo: { path: /repo, notify: *choice } }\n';
  let puts = 0;
  const state = await settingsState(text, { fetch: async (_url, options) => {
    if (options?.method === 'PUT') puts++;
    return { ok: true, json: async () => ({ content: text }) };
  } });
  state.settingsNotifPickStatusMode('off');
  await assert.rejects(state._settingsWrite(), /Edit the file directly/);
  assert.equal(await state.saveSettings(), false);
  assert.equal(puts, 0);
  assert.equal(state._settingsRawText, text);
  assert.deepEqual(yaml.parse(text, { merge: true }).projects.repo.notify, ['done']);
});

test('global status presets save, reload, and never call ticket autosave', async () => {
  let raw = settingsFixture;
  const state = await settingsState(raw, { fetch: async (_url, options) => {
    if (!options) return { ok: true, json: async () => ({ content: raw }) };
    const body = JSON.parse(options.body);
    assert.equal(body.expected_content, raw);
    raw = body.content;
    return { status: 204 };
  }, state: { notifyChanged() { throw new Error('Settings must not autosave a ticket'); } } });
  for (const mode of state.settingsNotifStatusModes()) {
    state.settingsNotifPickStatusMode(mode.key);
    assert.deepEqual(Array.from(state.settingsConfig.notifications.default_statuses), Array.from(mode.statuses));
    assert.notEqual(state.settingsConfig.notifications.default_statuses, mode.statuses);
    assert.deepEqual(Array.from(state.settingsChangedPaths()), ['notifications.default_statuses']);
    assert.equal(state.settingsPathDirty('notifications'), true);
    assert.equal(state.settingsRestartPending(), 0);
    assert.equal(await state.saveSettings(), true);
    assert.equal(state.settingsDirty(), false);
    const reopened = await settingsState(raw);
    assert.equal(reopened.settingsNotifStatusMode(), mode.key);
    assert.deepEqual(yaml.parse(raw).notifications.default_statuses, Array.from(mode.statuses));
  }
});

test('opening custom controls leaves missing defaults unset; Off writes an explicit empty list', async () => {
  const state = await settingsState();
  state.settingsNotifStatusesOpen = true;
  state.settingsNotifPickStatusMode('custom');
  assert.equal(state.settingsConfig.notifications.default_statuses, null);
  assert.equal(state.settingsDirty(), false);
  state.settingsNotifPickStatusMode('off');
  assert.equal(state.settingsNotifStatusMode(), 'off');
  assert.deepEqual(Array.from(state.settingsChangedPaths()), ['notifications.default_statuses']);
  assert.match(state.settingsNotifStatusesEcho(), /default_statuses: \[\]/);
  assert.deepEqual(yaml.parse(await state._settingsWrite()).notifications.default_statuses, []);
  state.discardSettings();
  assert.equal(state.settingsNotifStatusMode(), 'unset');
  assert.equal(state.settingsNotifStatusesOpen, false);
  assert.equal(state.settingsDirty(), false);
});

test('notification routing and channel edits leave missing status defaults unset', async () => {
  const state = await settingsState();
  state.settingsNotifToggleDefault('hook');
  state.settingsNotifChannel('hook').url = 'https://changed.invalid';
  state.settingsConfig.notifications.enabled = false;
  const written = await state._settingsWrite();
  assert.equal(yaml.parseDocument(written).hasIn(['notifications', 'default_statuses']), false);
  assert.equal(state.settingsNotifStatusMode(), 'unset');
  assert.equal(state.settingsChangedPaths().includes('notifications.default_statuses'), false);
});

const pluginChannelYAML = `notifications:
  channels:
    team:
      type: slack/message
      secret_env: SLACK_BOT_TOKEN
      with:
        channel: 'C001' # keep channel ID
        thread: true
        limit: 9007199254740991
        tags: [ops, mail]
`;
const pluginChannelTypes = [{ type: 'slack/message', plugin: 'slack', secret: true, fields: [
  { name: 'channel', type: 'string', required: true, sensitive: true },
  { name: 'thread', type: 'bool' },
  { name: 'limit', type: 'int' },
  { name: 'tags', type: 'string_list' },
] }];

for (const listed of [true, false]) {
  test(`Settings ${listed ? 'saves' : 'blocks'} an unrelated edit with a ${listed ? 'listed' : 'missing'} plugin type`, async () => {
    let saved;
    const config = { channel_types: listed ? pluginChannelTypes : [{ ...pluginChannelTypes[0], type: 'slack/message ' }] };
    const state = await settingsState(pluginChannelYAML, { state: { configCache: config }, fetch: async (url, options) => {
      if (url === '/api/config') return { ok: true, json: async () => config };
      assert.equal(url, '/api/config/raw');
      if (!options) return { ok: true, json: async () => ({ content: pluginChannelYAML }) };
      assert.equal(options.method, 'PUT');
      saved = JSON.parse(options.body).content;
      return { status: 204 };
    } });
    state.settingsConfig.notifications.enabled = false;
    assert.equal(await state.saveSettings(), listed, state.settingsErrors.join('\n'));
    if (listed) {
      const parse = text => yaml.parse(text, { intAsBigInt: true }).notifications;
      assert.equal(parse(saved).enabled, false);
      assert.deepEqual(parse(saved).channels, parse(pluginChannelYAML).channels);
    } else {
      assert.equal(saved, undefined);
      assert.match(state.settingsErrors.join('\n'), /unknown type "slack\/message"\. Verify the plugin in the config file, then reload the daemon\./);
    }
  });
}

test('changing a plugin credential source keeps the with mapping', async () => {
  let raw = pluginChannelYAML;
  const config = { channel_types: pluginChannelTypes };
  const state = await settingsState(raw, { state: { configCache: config }, fetch: async (url, options) => {
    if (url === '/api/config') return { ok: true, json: async () => config };
    assert.equal(url, '/api/config/raw');
    if (!options) return { ok: true, json: async () => ({ content: raw }) };
    assert.equal(options.method, 'PUT');
    const body = JSON.parse(options.body);
    assert.equal(body.expected_content, raw);
    raw = body.content;
    return { status: 204 };
  } });
  assert.equal(state.settingsNotifSecretMode('team'), 'env');
  const parse = text => yaml.parse(text, { intAsBigInt: true });
  const original = parse(raw).notifications.channels.team.with;
  const preview = state.settingsNotifPluginFieldsText(state.settingsNotifChannel('team').type);
  assert.match(preview, /channel: string · required · sensitive/);
  assert.match(preview, /thread: bool · optional/);
  assert.doesNotMatch(preview, /C001|true|9007199254740991|ops|mail/);
  assert.match(state.settingsNotifPluginFieldsText('slack/unknown'), /Field metadata is not available/);
  state.settingsNotifChannel('team').secret_env = 'NEW_SLACK_TOKEN';
  assert.equal(await state.saveSettings(), true, state.settingsErrors.join('\n'));
  assert.deepEqual(parse(raw).notifications.channels.team, { type: 'slack/message', secret_env: 'NEW_SLACK_TOKEN', with: original });
  state.settingsNotifSetSecretMode('team', 'file');
  state.settingsNotifChannel('team').secret_file = '/run/slack-token';
  assert.equal(await state.saveSettings(), true, state.settingsErrors.join('\n'));
  assert.deepEqual(parse(raw).notifications.channels.team, { type: 'slack/message', secret_file: '/run/slack-token', with: original });
  assert.match(raw, /channel: 'C001' # keep channel ID/);
});

for (const inherited of [false, true]) {
  test(`credential edits keep the Telegram review block and a type change drops it (merged: ${inherited})`, async () => {
    const review = `review: # who can approve
        allowed_user_ids: ['123456'] # keep quoted
        handler: reviews/outcome`;
    const text = inherited ? `notifications:
  channels:
    team:
      <<:
        type: telegram
        secret_env: BOT_TOKEN
        chat_id: '5'
        ${review.replaceAll('\n', '\n  ')}
` : `notifications:
  channels:
    team:
      type: telegram
      secret_env: BOT_TOKEN
      chat_id: '5'
      ${review}
`;
    const team = source => yaml.parse(source, { merge: true }).notifications.channels.team;
    const want = { allowed_user_ids: ['123456'], handler: 'reviews/outcome' };
    const state = await settingsState(text);
    state.settingsNotifSetSecretMode('team', 'file');
    state.settingsNotifChannel('team').secret_file = '/run/bot-token';
    const credential = await state._settingsWrite();
    assert.equal(team(credential).secret_file, '/run/bot-token');
    assert.deepEqual(team(credential).review, want);
    assert.match(credential, /review:\s+# who can approve\s+allowed_user_ids: \[ ?'123456' ?\] # keep quoted/);

    state.settingsNotifChannel('team').type = 'mattermost';
    assert.equal(team(await state._settingsWrite()).review ?? null, null);
    state.settingsNotifChannel('team').type = 'telegram';
    assert.deepEqual(team(await state._settingsWrite()).review, want);
  });

  test(`a Telegram channel added again under the same name does not keep the approvers (inherited: ${inherited})`, async () => {
    const fields = `type: telegram
      secret_env: BOT_TOKEN
      chat_id: '5'
      review: { allowed_user_ids: ['123456'] }`;
    const text = `notifications:
  channels:
    team:
      ${inherited ? '<<:\n        ' + fields.replaceAll('\n', '\n  ') : fields}
`;
    for (const chat of ['5', '6']) {
      const state = await settingsState(text);
      state.settingsNotifRemoveChannel('team');
      state.settingsNewChannelName = 'team';
      state.settingsNotifAddChannel();
      Object.assign(state.settingsNotifChannel('team'), { secret_env: 'BOT_TOKEN', chat_id: chat });
      assert.deepEqual([...state.settingsChangedPaths()], ['notifications.channels.team']);
      const hunk = state.settingsDiffHunks().find(({ path }) => path === 'notifications.channels.team');
      assert.ok(hunk.lines.some(({ kind, text }) => kind === 'del' && text.startsWith('review:')));
      const saved = yaml.parse(await state._settingsWrite(), { merge: true }).notifications.channels.team;
      assert.equal(saved.review ?? null, null);
      assert.equal(saved.chat_id, chat);
    }
  });
}

test('plugin type lookup and credential edits preserve exact catalog names', async () => {
  const type = 'slack/message ';
  const raw = pluginChannelYAML.replace('type: slack/message', `type: '${type}'`);
  const spaced = { ...pluginChannelTypes[0], type, secret: false };
  for (const channel_types of [[spaced], [...pluginChannelTypes, spaced]]) {
    const state = await settingsState(raw, { state: { configCache: { channel_types } } });
    assert.equal(state.settingsNotifTarget(state.settingsNotifChannel('team')), type);
    assert.equal(state.settingsNotifTypeSpec(type).secret, 'A credential is optional for this channel type.');
    state.settingsNotifSetSecretMode('team', 'none');
    assert.equal(state.settingsClientIssues().length, 0);
    const channel = yaml.parse(await state._settingsWrite()).notifications.channels.team;
    assert.equal(channel.type, type);
    assert.equal(channel.secret_env, undefined);
  }
  const required = await settingsState(pluginChannelYAML, { state: { configCache: { channel_types: pluginChannelTypes } } });
  required.settingsNotifChannel('team').secret_env = '';
  assert.match(required.settingsClientIssues().find(i => i.key.at(-1) === 'secret_env').message,
    /slack\/message requires a credential\. Set secret_env to an environment variable name or secret_file to a file path\./);
});

test('the notification diff keeps built-in fields only for unknown types without a slash', async () => {
  const state = await settingsState('notifications: { channels: { hook: { type: webhook, url: "https://example.invalid" } } }\n');
  const channel = state.settingsNotifChannel('hook');
  for (const [type, showsURL] of [['', true], ['unknown', true], ['plugin/unknown', false]]) {
    channel.type = type;
    const hunk = state.settingsDiffHunks().find(h => h.path === 'notifications.channels.hook');
    assert.equal(hunk.lines.some(line => line.kind !== 'del' && line.text.startsWith('url:')), showsURL);
    assert.ok(state.settingsClientIssues().some(i => i.key.at(-1) === 'type'));
  }
});

test('plugin channel credential edits preserve literal names and large YAML integers', async () => {
  const text = `notifications:
  channels:
    1.0: { type: slack/message, with: { description: decimal } }
    1: { type: slack/message, with: { description: integer } }
    0x1: { type: slack/message, with: { limit: 9007199254740993 } }
`;
  const state = await settingsState(text);
  assert.deepEqual([...state.settingsNotifChannelNames()], ['0x1', '1', '1.0']);
  state.settingsNotifChannel('1.0').secret_env = 'DECIMAL_TOKEN';
  const saved = await state._settingsWrite();
  const reopened = await settingsState(saved);
  assert.equal(reopened.settingsNotifChannel('1.0').secret_env, 'DECIMAL_TOKEN');
  assert.equal(reopened.settingsNotifChannel('1').secret_env, '');
  const mappings = source => {
    const doc = yaml.parseDocument(source, { intAsBigInt: true });
    const channels = doc.getIn(['notifications', 'channels']);
    return channels.items.map(pair => [pair.key.source, pair.value.get('with').toJS(doc)]);
  };
  assert.deepEqual(mappings(saved), mappings(text));
});

for (const mode of ['none', 'file']) {
  for (const override of [false, true]) {
    test(`changing a merged plugin credential to ${mode} retains sibling channels (explicit override: ${override})`, async () => {
      const text = `notifications:
  <<:
    channels:
      team:
        <<:
          type: slack/message
          secret_env: INHERITED_TOKEN # keep merged source
          with: { channel: 'C001' } # keep merged settings
${override ? '        secret_env: OVERRIDE_TOKEN\n' : ''}      other: { type: webhook, url: 'https://other.invalid' }
  default: [team, other]
`;
      const config = { channel_types: [{ ...pluginChannelTypes[0], secret: false }] };
      const state = await settingsState(text, { state: { configCache: config } });
      assert.equal(state.settingsNotifSecretMode('team'), 'env');
      state.settingsNotifSetSecretMode('team', mode);
      if (mode === 'file') state.settingsNotifChannel('team').secret_file = '/run/slack-token';
      const saved = await state._settingsWrite();
      const parse = text => yaml.parse(text, { merge: true }).notifications;
      const expected = parse(text);
      expected.channels.team.secret_env = '';
      if (mode === 'file') expected.channels.team.secret_file = '/run/slack-token';
      assert.deepEqual(parse(saved), expected);
      assert.match(saved, /secret_env: INHERITED_TOKEN # keep merged source/);
      assert.match(saved, /with: \{ channel: 'C001' \} # keep merged settings/);
      assert.equal(yaml.parseDocument(saved).hasIn(['notifications', 'channels']), false);
      const reopened = await settingsState(saved, { state: { configCache: config } });
      assert.equal(reopened.settingsNotifSecretMode('team'), mode);
    });
  }
}

for (const [label, text, anchor] of [
  ['an anchor used by the channel settings', `notifications:
  channels:
    team:
      type: slack/message
      secret_env: &token OLD_TOKEN
      with: { channel: *token }
`, 'token'],
  ['an inherited channel map shared by an alias', `notifications:
  <<: [&base { channels: { team: { type: slack/message, secret_env: OLD_TOKEN } } }, *base]
`, 'base'],
]) {
  test(`Settings refuses to change ${label}`, async () => {
    let puts = 0;
    const state = await settingsState(text, { state: { configCache: { channel_types: pluginChannelTypes } }, fetch: async (_url, options) => {
      if (options?.method === 'PUT') puts++;
      return { ok: true, json: async () => ({ content: text }) };
    } });
    const channel = state.settingsNotifChannel('team');
    channel.secret_env = 'NEW_TOKEN';
    assert.equal(await state.saveSettings(), false);
    assert.match(state.settingsErrors.join('\n'), new RegExp(`changes shared YAML anchor &${anchor}.*Edit the file directly`));
    state.settingsNotifSetSecretMode('team', 'file');
    channel.secret_file = '/run/slack-token';
    assert.equal(await state.saveSettings(), false);
    assert.equal(puts, 0);
    assert.equal(state._settingsRawText, text);
  });
}

test('switching a credential alias leaves the shared source and channel with aliases in place', async () => {
  const text = `environment: { OTHER: &token OLD_TOKEN }
notifications:
  channels:
    team:
      type: slack/message
      secret_env: *token
      with: { channel: *token }
`;
  const state = await settingsState(text);
  state.settingsNotifSetSecretMode('team', 'file');
  state.settingsNotifChannel('team').secret_file = '/run/slack-token';
  const saved = await state._settingsWrite();
  assert.match(saved, /OTHER: &token OLD_TOKEN/);
  assert.match(saved, /with: \{ channel: \*token \}/);
  assert.deepEqual(yaml.parse(saved).notifications.channels.team, {
    type: 'slack/message', secret_file: '/run/slack-token', with: { channel: 'OLD_TOKEN' },
  });
});

test('clearing all default status chips persists Off instead of removing the preference', async () => {
  const state = await settingsState('notifications: { default_statuses: [waiting] }\n');
  state.settingsNotifToggleStatus('waiting');
  assert.equal(state.settingsNotifStatusMode(), 'off');
  const doc = yaml.parseDocument(await state._settingsWrite());
  assert.equal(doc.hasIn(['notifications', 'default_statuses']), true);
  assert.deepEqual(doc.toJS().notifications.default_statuses, []);
});

test('custom status chips use edited statuses, retain unknown selections for removal, and honor save locks', async () => {
  const state = await settingsState('notifications: { default_statuses: [old_status] }\n');
  state.configCache = { custom_statuses: ['stale_status'] };
  state.settingsNewStatus = 'fresh_status';
  state.settingsAddStatus();
  assert.ok(state.settingsNotifStatusChoices().includes('fresh_status'));
  assert.ok(state.settingsNotifStatusChoices().includes('old_status'));
  assert.equal(state.settingsNotifStatusChoices().includes('stale_status'), false);
  state.settingsNotifToggleStatus('old_status');
  state.settingsNotifToggleStatus('fresh_status');
  state.settingsNotifToggleStatus('waiting');
  assert.equal(state.settingsNotifStatusMode(), 'custom');
  assert.equal(state.settingsNotifStatusOn('fresh_status'), true);
  assert.deepEqual(Array.from(state.settingsClientErrors()), []);
  const written = await state._settingsWrite();
  const reopened = await settingsState(written);
  assert.equal(reopened.settingsNotifStatusMode(), 'custom');
  assert.deepEqual(Array.from(reopened.settingsConfig.notifications.default_statuses), ['fresh_status', 'waiting']);
  state.settingsSaving = true;
  state.settingsNotifPickStatusMode('off');
  state.settingsNotifToggleStatus('waiting');
  assert.deepEqual(Array.from(state.settingsConfig.notifications.default_statuses), ['fresh_status', 'waiting']);
});

test('global status edits preserve unrelated notification and project YAML nodes', async () => {
  const text = `# retain root comment
projects:
  repo: # keep repo
    path: /repo
    notify: [] # project Off
    future: { unknown: keep }
notifications:
  default_statuses: [qa]
  default: [hook] # destinations
  enabled: false # delivery stays off
  all_changes: true # preserve origins
  channels:
    hook: # channel comment
      type: webhook
      url: 'https://example.invalid'
      headers: { X-Trace: keep } # header comment
  future: { untouched: yes }
statuses: [qa]
`;
  const state = await settingsState(text);
  const before = state._settingsDoc;
  state.settingsNotifPickStatusMode('needs');
  const written = await state._settingsWrite();
  const after = yaml.parseDocument(written);
  assert.deepEqual(Array.from(state.settingsChangedPaths()), ['notifications.default_statuses']);
  for (const key of [['projects'], ['statuses'], ...['default', 'enabled', 'all_changes', 'channels', 'future'].map(key => ['notifications', key])]) {
    assert.equal(after.getIn(key, true).toString(), before.getIn(key, true).toString(), key.join('.'));
  }
  for (const comment of ['retain root comment', 'keep repo', 'project Off', 'destinations', 'delivery stays off', 'preserve origins', 'channel comment', 'header comment']) {
    assert.ok(written.includes('# ' + comment), comment);
  }
  assert.deepEqual(after.toJS().notifications.default_statuses, ['paused', 'human_review', 'waiting']);
});

for (const statuses of [['none'], ['missing_status'], ['paused', 'none']]) {
  test(`global notification statuses reject ${statuses.join(', ')} without sending a save`, async () => {
    let requests = 0;
    const state = await settingsState('statuses: [none]\n', { fetch: async () => { requests++; } });
    state.settingsConfig.notifications.default_statuses = statuses;
    const issue = state.settingsClientIssues().find(issue => issue.key.join('.') === 'notifications.default_statuses');
    assert.equal(issue?.blocking, true);
    assert.match(issue.message, /notifications.default_statuses/);
    assert.equal(state.settingsFieldIssue('notif-default_statuses'), issue.message);
    assert.equal(await state.saveSettings(), false);
    assert.equal(requests, 0);
  });
}

test('global default validation accepts all known statuses without destinations or delivery', async () => {
  const state = await settingsState('statuses: [qa]\nnotifications: { enabled: false }\n');
  state.settingsConfig.notifications.default_statuses = [...state.settingsBuiltinStatuses, 'archived', 'waiting', 'qa'];
  assert.deepEqual(Array.from(state.settingsClientErrors()), []);
  state.settingsRemoveStatus('qa');
  assert.match(state.settingsClientErrors().join(' '), /notifications.default_statuses.*qa/);
});

test('notification default search and field reveal focus the status control', async () => {
  let focused = false;
  const lookedUp = [];
  const state = await settingsState(settingsFixture, { document: { getElementById(id) {
    lookedUp.push(id);
    return id === 'notif-default_statuses' ? {
      getClientRects: () => [{}], focus() { focused = true; }, scrollIntoView() {},
    } : null;
  } } });
  const field = state.settingsFieldCatalogue().find(field => field.configKey === 'notifications.default_statuses');
  assert.equal(field.section, 'notifications');
  assert.equal(field.target, 'notif-default_statuses');
  assert.match(field.help, /live Pi questions/);
  for (const query of ['default_statuses', 'Default notification statuses', 'explicit starts']) {
    state.settingsQuery = query;
    assert.ok(state.settingsSearchResults().some(result => result.id === field.id));
  }
  await state.settingsRevealField(field.id, false);
  assert.equal(state.settingsSection, 'notifications');
  assert.equal(focused, true);
  assert.ok(lookedUp.includes('notif-default_statuses'));
});

for (const [value, valid] of [['0', true], ['+0', true], ['-0', true], ['1h30m', true], ['-.5h', true], ['1h+30m', false], ['.5ms', true], ['-5m', true]]) {
  test(`duration advisory ${value}`, async () => assert.equal((await settingsState()).settingsDurationValid(value), valid));
}
