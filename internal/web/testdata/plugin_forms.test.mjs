import assert from 'node:assert/strict';
import test from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { kontoraBoard } from '../ui/board.js';
import { pluginForms } from '../ui/plugin_forms.js';
import { kontoraSettings } from '../ui/settings.js';
import * as yaml from '../static/vendor/yaml@2.9.1/yaml.mjs';
import { deferred } from './settings_fixtures.mjs';

const raw = `# board configuration
plugins:
  ci:
    package: './ci' # retain package
    grants: [state.read]
    with:
      label: 'old' # label comment
      auth: CI_TOKEN
      options:
        limit: 3
        stable: yes # sibling
      checks:
        - name: lint
        - name: test # retain test
          required: true
      labels: [linux]
      opaque: 9007199254740993
notifications:
  channels:
    ops.team:
      type: ci/post
      secret_env: CHANNEL_TOKEN
      with: {room: dev} # channel
pipelines:
  build.ci:
    nodes:
      - {id: first, type: action, mode: ci/check, with: {dispatch: false}}
      - {id: second, type: action, mode: ci/check}
      - id: last
        type: wait
        mode: ci/check
        inputs: [delivery.commit] # keep binding
        with: {delay: 30s}
    edges: []
`;
const forms = [
  { kind: 'plugin', id: 'ci', fields: [
    { name: 'label', type: 'string', required: true, min_length: 1, doc: 'Display name' },
    { name: 'auth', type: 'credential', sensitive: true },
    { name: 'options', type: 'object', fields: [{ name: 'limit', type: 'int', min: 0, max: 8 }] },
    { name: 'checks', type: 'list', items: { type: 'object', fields: [
      { name: 'name', type: 'string', required: true }, { name: 'required', type: 'bool' },
    ] } },
    { name: 'labels', type: 'string_list', min_items: 1 },
    { name: 'enabled', type: 'bool', default: false },
  ] },
  { kind: 'channel', id: 'ci/post', fields: [{ name: 'room', type: 'string', enum: ['dev', 'ops'] }] },
  { kind: 'action', id: 'ci/check', fields: [{ name: 'dispatch', type: 'bool' }] },
  { kind: 'wait', id: 'ci/check', fields: [{ name: 'delay', type: 'duration' }] },
  { kind: 'wait', id: 'another/check', fields: [{ name: 'unrelated', type: 'int' }] },
];
const plugin = ['plugins', 'ci', 'with'];
const channel = ['notifications', 'channels', 'ops.team', 'with'];
const node = i => ['pipelines', 'build.ci', 'nodes', i, 'with'];
const response = (data, status = 200) => ({ status, ok: status < 400, json: async () => data });

async function fixture(t, text = raw, fields = forms) {
  const listeners = new Map();
  const original = globalThis.document;
  globalThis.document = {
    addEventListener(type, fn) { assert.ok(!listeners.has(type)); listeners.set(type, fn); },
    removeEventListener(type, fn) { if (fn === listeners.get(type)) listeners.delete(type); },
  };
  const app = Object.assign(kontoraSettings(), pluginForms(), {
    _settingsYAML: yaml, currentView: 'settings', _escapeHtml: kontoraBoard()._escapeHtml,
    configCache: { channel_types: [{ type: 'ci/post', plugin: 'ci', secret: true }] },
    async refreshConfigCache() {},
  });
  t.after(() => {
    app.destroySettingsLifecycle();
    assert.equal(listeners.size, 0);
    if (original === undefined) delete globalThis.document; else globalThis.document = original;
  });
  const server = {
    text, puts: [], requests: [], catalog: () => response({ board: 'primary', revision: 'v1', forms: fields }),
    write({ content }) { this.text = content; return response({}, 204); },
  };
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    server.requests.push(url);
    if (url === '/api/plugins/catalog') return server.catalog();
    assert.equal(url, '/api/config/raw');
    if (!opts?.method) return response({ content: server.text });
    assert.equal(opts.method, 'PUT');
    const body = JSON.parse(opts.body);
    server.puts.push(body);
    return server.write(body);
  });
  app.pluginFormsInit();
  app.pluginFormsInit();
  await app.openSettings();
  await setImmediate();
  const html = () => app.pluginFormsMarkup();
  const send = (token, value, edit) => {
    const type = edit ? 'click' : 'input';
    listeners.get(type)({ type, target: { value, dataset: { pluginSetting: token, edit }, closest() { return this; } } });
  };
  const input = (key, value) => {
    const id = app.settingsFieldID(key);
    const match = html().match(new RegExp(`<(?:input|select|textarea) id="${id}" data-plugin-setting="(\\d+)"`));
    assert.ok(match, `missing ${JSON.stringify(key)}`);
    send(match[1], value);
  };
  const click = label => {
    const match = [...html().matchAll(/data-plugin-setting="(\d+)" data-edit="(\w+)" aria-label="([^"]+)"/g)].find(m => m[3] === label);
    assert.ok(match, `missing ${label}`);
    send(match[1], '', match[2]);
  };
  return { app, server, html, input, click };
}

test('one conditional Settings save edits each configured instance without exporting defaults or replacing YAML siblings', async t => {
  const { app, server, html, input } = await fixture(t);
  assert.deepEqual(server.requests, ['/api/config/raw', '/api/plugins/catalog']);
  const initial = html();
  for (const label of ['plugin ci', 'channel ops.team', 'action build.ci / first', 'action build.ci / second', 'wait build.ci / last']) {
    assert.ok(initial.includes(`aria-label="${label}"`), label);
  }
  assert.match(initial, /Display name/);
  assert.match(initial, /Default: false/);
  assert.doesNotMatch(initial, /CI_TOKEN|CHANNEL_TOKEN|unrelated|opaque/);
  assert.equal(app.settingsDirty(), false);
  app.settingsQuery = 'ci/post';
  assert.ok(app.settingsSearchResults().some(field => field.label === 'room' && field.section === 'general'));
  app.settingsQuery = '';
  input([...plugin, 'label'], '2026-03-01');
  input([...plugin, 'options', 'limit'], '0');
  input([...channel, 'room'], 'ops');
  input([...node(1), 'dispatch'], 'true');
  input([...node(2), 'delay'], '1m');
  app.settingsNotifChannel('ops.team').secret_env = 'BOT_TOKEN';
  app.settingsConfig.general.branch_prefix = 'feature';
  assert.equal(app.settingsChangedPaths().length, 7);
  assert.equal(app.settingsDiffHunks().length, 7);
  assert.equal(await app.saveSettings(), true, app.settingsErrors.join('\n'));
  assert.equal(server.puts.length, 1);
  assert.equal(server.puts[0].expected_content, raw);
  const saved = yaml.parse(server.text, { intAsBigInt: true });
  assert.deepEqual(saved.plugins.ci.with, {
    ...yaml.parse(raw, { intAsBigInt: true }).plugins.ci.with,
    label: '2026-03-01', options: { limit: 0n, stable: 'yes' },
  });
  assert.equal(saved.branch_prefix, 'feature');
  assert.deepEqual(saved.notifications.channels['ops.team'], { type: 'ci/post', secret_env: 'BOT_TOKEN', with: { room: 'ops' } });
  assert.deepEqual(saved.pipelines['build.ci'].nodes.map(n => n.with), [{ dispatch: false }, { dispatch: true }, { delay: '1m' }]);
  for (const comment of raw.match(/# .+/g)) assert.ok(server.text.includes(comment), comment);
  assert.equal(app.settingsDirty(), false);
  assert.ok(app.settingsSavedAt);
  assert.match(html(), /value="2026-03-01"/);
});

test('editing a default object shows and writes the siblings that the new mapping would replace', async t => {
  const fields = [{ kind: 'plugin', id: 'ci', fields: [
    { name: 'options', type: 'object', default: { limit: 3, retry: { count: 0, strict: false }, tags: ['2026-03-01'] }, fields: [
      { name: 'limit', type: 'int' },
      { name: 'retry', type: 'object', default: { count: 8 }, fields: [
        { name: 'count', type: 'int' }, { name: 'strict', type: 'bool', default: true },
      ] },
      { name: 'tags', type: 'string_list' },
      { name: 'delay', type: 'duration', default: '2m' },
    ] },
    { name: 'label', type: 'string' },
  ] }];
  const { app, server, html, input } = await fixture(t, 'plugins: {ci: {}}', fields);
  assert.match(html(), /value="3"/);
  assert.match(html(), /value="false" selected/);
  assert.equal(app.settingsDirty(), false);
  input([...plugin, 'label'], 'build');
  assert.deepEqual(yaml.parse(await app._settingsWrite()).plugins.ci.with, { label: 'build' });
  const limit = [...plugin, 'options', 'limit'];
  input(limit, '4');
  const diff = Object.fromEntries(app.settingsDiffHunks().map(h => [h.path, h.lines]));
  assert.deepEqual(diff['plugins.ci.with.options.limit'], [{ kind: 'del', text: '3' }, { kind: 'add', text: '4' }]);
  for (const [path, text] of [['retry.count', '0'], ['retry.strict', 'false'], ['tags[0]', '2026-03-01']]) {
    assert.ok(diff['plugins.ci.with.options.' + path].some(line => line.kind === 'add' && line.text === text), path);
  }
  input(limit, '3');
  assert.deepEqual(app.settingsChangedPaths(), ['plugins.ci.with.label']);
  input(limit, '5');
  assert.equal(await app.saveSettings(), true, app.settingsErrors.join('\n'));
  assert.deepEqual(yaml.parse(server.text).plugins.ci.with, {
    label: 'build', options: { limit: 5, retry: { count: 0, strict: false }, tags: ['2026-03-01'] },
  });
  assert.match(server.text, /"2026-03-01"/);
});

test('a configured object overrides its default, but an absent list inside it keeps its default items', async t => {
  const fields = [{ kind: 'plugin', id: 'ci', fields: [
    { name: 'options', type: 'object', default: { limit: 7 }, fields: [
      { name: 'limit', type: 'int' },
      { name: 'checks', type: 'list', default: [{ name: 'lint' }, { name: 'build', enabled: false }],
        items: { type: 'object', fields: [{ name: 'name', type: 'string' }, { name: 'enabled', type: 'bool' }] } },
    ] },
  ] }];
  const { app, html, input, click } = await fixture(t, 'plugins: {ci: {with: {options: {}}}}', fields);
  assert.doesNotMatch(html(), /value="7"/);
  assert.match(html(), /value="lint"/);
  const name = [...plugin, 'options', 'checks', 1, 'name'];
  input(name, 'test');
  const options = async () => yaml.parse(await app._settingsWrite()).plugins.ci.with.options;
  assert.deepEqual(await options(), { checks: [{ name: 'lint' }, { name: 'test', enabled: false }] });
  input(name, 'build');
  assert.equal(app.settingsDirty(), false);
  click('Unset options.checks[1].name');
  assert.deepEqual(await options(), { checks: [{}, { name: 'build', enabled: false }] });
  click('Restore options.checks[1].name');
  assert.equal(app.settingsDirty(), false);
  click('Remove options.checks[1]');
  assert.deepEqual(await options(), { checks: [{ name: 'build', enabled: false }] });
  click('Remove options.checks[1]');
  assert.deepEqual(await options(), { checks: [] });
});

test('list editing keeps the original nodes for remaining items and validates typed constraints', async t => {
  const { app, server, input, click } = await fixture(t);
  click('Remove checks[1]');
  click('Add item checks');
  input([...plugin, 'checks', 1, 'name'], 'coverage');
  input([...plugin, 'checks', 1, 'required'], 'false');
  click('Remove labels[1]');
  input([...plugin, 'options', 'limit'], '9');
  assert.equal(await app.saveSettings(), false);
  assert.match(app.settingsErrors.join(' '), /at least 1/);
  assert.match(app.settingsErrors.join(' '), /at most 8/);
  assert.equal(server.puts.length, 0);
  input([...plugin, 'options', 'limit'], '3');
  click('Add item labels');
  input([...plugin, 'labels', 0], 'macOS');
  const written = await app._settingsWrite();
  assert.match(written, /# retain test/);
  const values = yaml.parse(written).plugins.ci.with;
  assert.deepEqual(values.checks, [{ name: 'test', required: true }, { name: 'coverage', required: false }]);
  assert.deepEqual(values.labels, ['macOS']);
});

test('sensitive values, markup and literal field names stay out of HTML attributes, search and review text', async t => {
  const fields = [{ kind: 'plugin', id: 'ci', fields: [
    { name: '__proto__', type: 'string', doc: '<svg onload="alert(1)">' },
    { name: 'a.b', type: 'string', enum: ['"><img src=x>', 'new'] },
    { name: 'auth', type: 'credential', sensitive: true, default: 'PRIVATE_DEFAULT' },
  ] }];
  const { app, input, html } = await fixture(t, `plugins:\n  ci:\n    with:\n      __proto__: '\"><button x-init="boom">'\n      auth: OLD_TOKEN\n`, fields);
  input([...plugin, 'auth'], 'NEXT_TOKEN');
  input([...plugin, 'a.b'], 'new');
  input([...plugin, '__proto__'], 'false');
  assert.doesNotMatch(html(), /<svg|<img|<button x-init|OLD_TOKEN|NEXT_TOKEN|PRIVATE_DEFAULT/);
  assert.match(html(), /&lt;svg/);
  const preview = JSON.stringify([app.settingsFieldCatalogue(), app.settingsDiffHunks(), app.settingsReviewPreview()]);
  assert.doesNotMatch(preview, /OLD_TOKEN|NEXT_TOKEN|PRIVATE_DEFAULT/);
  assert.match(preview, /Sensitive change hidden/);
  assert.deepEqual(yaml.parse(await app._settingsWrite()).plugins.ci.with,
    { ['__proto__']: 'false', auth: 'NEXT_TOKEN', 'a.b': 'new' });
});

test('discard restores the field controls, and removing a channel also drops its pending with edit', async t => {
  const { app, input, click, html } = await fixture(t);
  input([...plugin, 'label'], 'draft');
  click('Unset auth');
  assert.equal(app.settingsNeedsProtection(), true);
  assert.ok(!('auth' in yaml.parse(await app._settingsWrite()).plugins.ci.with));
  app.discardSettings();
  assert.match(html(), /value="old"/);
  assert.equal(await app._settingsWrite(), raw);
  input([...channel, 'room'], 'ops');
  app.settingsNotifRemoveChannel('ops.team');
  assert.doesNotMatch(html(), /channel ops.team/);
  assert.deepEqual(yaml.parse(await app._settingsWrite()).notifications.channels, {});
});

for (const stage of ['read', 'write']) test(`another writer wins at the ${stage} check without losing the plugin draft`, async t => {
  const { app, input, server, html } = await fixture(t);
  input([...plugin, 'label'], 'draft');
  const other = raw.replace('old', 'another writer');
  if (stage === 'read') server.text = other;
  else server.write = () => {
    server.text = other;
    return response({ error: 'config changed during save' }, 409);
  };
  assert.equal(await app.saveSettings(), false);
  assert.equal(server.text, other);
  assert.equal(server.puts.length, stage === 'read' ? 0 : 1);
  assert.match(app.settingsErrors.join(' '), /changed/);
  assert.equal(app.settingsReloadWarning, '');
  assert.equal(app.settingsDirty(), true);
  assert.match(html(), /value="draft"/);
});

test('saved but not reloaded rebases the plugin fields and offers an explicit conditional retry', async t => {
  const { app, input, server, html } = await fixture(t);
  input([...plugin, 'label'], 'persisted');
  server.write = ({ content }) => {
    server.text = content;
    return server.puts.length === 1 ? response({ code: 'config_saved_reload_failed', error: 'Saved, but reload failed' }, 500) : response({}, 204);
  };
  assert.equal(await app.saveSettings(), false);
  await setImmediate();
  assert.equal(server.puts.length, 1);
  assert.equal(app.settingsDirty(), false);
  assert.match(app.settingsReloadWarning, /Saved, but reload failed/);
  assert.match(html(), /value="persisted"/);
  assert.equal(await app.settingsRetryApply(), true);
  assert.deepEqual(server.puts[1], { content: server.text, expected_content: server.text });
  assert.equal(app.settingsReloadWarning, '');
});

for (const [label, text] of [
  ['shared anchor', `plugins: {ci: {with: &same {label: saved}}, other: {with: *same}}`],
  ['alias', `plugins: {other: {with: &same {label: saved}}, ci: {with: *same}}`],
  ['merge', `plugins: {ci: {<<: {with: {label: saved, sibling: preserved}}}}`],
]) test(`plugin settings refuse an ambiguous edit through YAML: ${label}`, async t => {
  const { app, server, input } = await fixture(t, text);
  input([...plugin, 'label'], 'unsafe');
  assert.equal(await app.saveSettings(), false);
  assert.equal(server.puts.length, 0);
  assert.match(app.settingsErrors.join(' '), /anchor|alias|literal YAML key/);
});

test('the applied catalog supplies channel fields even if the config summary is missing them', async t => {
  const { app, input } = await fixture(t);
  app.configCache = null;
  assert.match(app.settingsNotifPluginFieldsText('ci/post'), /General under Plugin settings/);
  app.settingsSaving = true;
  input([...channel, 'room'], 'ops');
  assert.equal(app.settingsDirty(), false);
  app.settingsSaving = false;
  input([...channel, 'room'], 'ops');
  assert.equal(app.settingsSectionChanges('general'), 1);
  assert.equal(await app.saveSettings(), true, app.settingsErrors.join('\n'));
});

test('new list and object settings preserve absence, empty values and nested field identities', async t => {
  const { app, input, click } = await fixture(t, 'plugins: {ci: {}}');
  click('Add item checks');
  input([...plugin, 'checks', 0, 'name'], 'lint');
  input([...plugin, 'options', 'limit'], '4');
  input([...plugin, 'enabled'], 'false');
  assert.deepEqual(yaml.parse(await app._settingsWrite()).plugins.ci.with,
    { checks: [{ name: 'lint' }], options: { limit: 4 }, enabled: false });
  app.settingsQuery = 'checks[1].name';
  assert.deepEqual(app.settingsSearchResults()[0].key, [...plugin, 'checks', 0, 'name']);
  click('Remove checks[1]');
  input([...plugin, 'options', 'limit'], '');
  input([...plugin, 'enabled'], '');
  assert.equal(app.settingsDirty(), false);
});

test('a stale catalog cannot resurrect a removed form, and discovery failure leaves YAML untouched', async t => {
  const { app, server, html } = await fixture(t);
  const late = deferred();
  server.catalog = () => late.promise;
  const pending = app.pluginFormsLoad();
  server.catalog = () => response({ board: 'primary', revision: 'v2', forms: [] });
  await app._settingsRefreshForm();
  late.resolve(response({ forms }));
  await pending;
  assert.equal(html(), '');
  server.catalog = () => response({ error: 'Denied <script>' }, 403);
  await app.pluginFormsLoad();
  assert.match(html(), /Denied &lt;script&gt;/);
  assert.equal(await app._settingsWrite(), raw);
});
