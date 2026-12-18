import assert from 'node:assert/strict';
import test from 'node:test';
import * as yaml from '../static/vendor/yaml@2.9.1/yaml.mjs';
import { settingsFixture, settingsState } from './settings_fixtures.mjs';

const withTemplates = settingsFixture + `
templates:
  # Review work the agent already did.
  review:
    name: Review
    pipeline: default
    title: Review {{ inputs.what }}
    body: Review it. # keep body comment
    inputs:
      - {id: what, label: What, type: text}
  docs:
    name: Docs
    pipeline: default
    title: Docs
    body: Write docs.
`;

test('a template is edited as its own YAML and other templates keep their comments', async () => {
  const state = await settingsState(withTemplates);
  assert.deepEqual([...state.settingsTemplateIDs()], ['docs', 'review']);
  assert.equal(state.settingsSectionSummary('templates'), '2 ticket templates');
  assert.match(state.settingsConfig.templates.review, /# keep body comment/);
  state.settingsConfig.templates.docs = 'name: Docs\npipeline: default\ntitle: Docs\nbody: Write better docs.\ngroup: Writing\ndefaults: {}\n';
  assert.deepEqual([...state.settingsChangedPaths()], ['templates.docs']);
  const saved = await state._settingsWrite();
  const config = yaml.parse(saved);
  assert.equal(config.templates.docs.body, 'Write better docs.');
  assert.equal(config.templates.docs.group, 'Writing');
  assert.match(saved, /# Review work the agent already did\./);
  assert.match(saved, /# keep body comment/);
  await state._settingsRebase(saved);
  assert.equal(state.settingsDirty(), false);
});

test('adding, removing and invalid template YAML', async () => {
  const state = await settingsState(withTemplates);
  state.settingsNewTemplateID = 'bad id';
  state.settingsAddTemplate();
  assert.equal(Object.hasOwn(state.settingsConfig.templates, 'bad id'), false);
  state.settingsNewTemplateID = 'triage';
  state.settingsAddTemplate();
  assert.equal(state.settingsOpenTemplate, 'triage');
  state.settingsRemoveTemplate('docs');
  let config = yaml.parse(await state._settingsWrite());
  assert.deepEqual(Object.keys(config.templates).sort(), ['review', 'triage']);
  assert.equal(config.templates.triage.pipeline, state.settingsPipelineNames()[0] || '');

  state.settingsConfig.templates.review = '- not\n- a mapping\n';
  assert.match(state.settingsTemplateIssue('review'), /must be a YAML mapping/);
  assert.ok(state.settingsClientErrors().some(message => message.startsWith('template "review"')));
  state.settingsConfig.templates.review = 'name: [unclosed\n';
  assert.match(state.settingsTemplateIssue('review'), /does not parse/);
  assert.equal(await state.saveSettings(), false, 'an invalid template blocks the save before any request');
});

test('a template save never overwrites a config.yaml edited elsewhere', async () => {
  let puts = 0;
  const external = withTemplates.replace('body: Write docs.', 'body: Edited in the file.');
  const state = await settingsState(withTemplates, { fetch: async (_url, options) => {
    if (options?.method === 'PUT') { puts++; return { status: 409, json: async () => ({ error: 'conflict' }) }; }
    return { ok: true, json: async () => ({ content: external }) };
  } });
  state.settingsConfig.templates.docs = state.settingsConfig.templates.docs.replace('Write docs.', 'Mine.');
  assert.equal(await state.saveSettings(), false);
  assert.equal(puts, 0);
  assert.match(state.settingsErrors[0], /changed on disk/);
});
