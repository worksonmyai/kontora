// The controller also uses these helpers for drafts, dirty checks and the diff.
// Pass them in so the Settings module does not ship a second copy.
export function createSettingsCodec({
  SETTINGS_GENERAL_FIELDS, SETTINGS_PROJECT_FIELDS, SETTINGS_NOTIFY_NONE,
  settingsClone, settingsEqualYAML, settingsChangedPaths, settingsPerAgentModel, settingsPerAgentEntries,
  settingsProjectModel, settingsProjectPlans, settingsProjectValue, settingsPluginChanges, settingsPluginPath,
  settingsNotifChannelModel, settingsNotifChannelValue,
}) {
  function parse(yaml, text, readPluginForms) {
    const doc = settingsParseYAML(yaml, text);
    if (doc.errors.length) throw new Error(doc.errors[0].message);
    return { doc, config: settingsDocumentModel(yaml, doc, readPluginForms) };
  }

  // A rejected save can leave edits in the old document. Start from the original
  // text and keep the new nodes outside Alpine's reactive proxies until validation passes.
  function write(yaml, submission) {
    const doc = settingsParseYAML(yaml, submission.raw);
    settingsAssertNumericCompatibility(yaml, doc);
    const plans = settingsProjectPlans(submission.config, submission.baseline);
    const changes = settingsChangedPaths(submission.config, submission.baseline);
    const pluginChanges = settingsPluginChanges(submission.config);
    if (!plans.length && !changes.length && !pluginChanges.length) return { content: submission.raw };
    try {
      const web = settingsWebYAML(yaml, doc);
      const { tokenFile } = settingsWebToken(yaml, doc, web);
      const listenHosts = settingsWebListenHosts(yaml, doc, web);
      const spellings = settingsYAMLSpellings(yaml, doc);
      const raw = settingsYAMLStringView(yaml, doc, true);
      const expected = settingsExpectedProjects(raw?.get('projects'), plans);
      const channelEdits = changes.some(path => path.startsWith('notifications.channels.'));
      if (channelEdits && raw?.has('notifications') && !doc.has('notifications')) {
        throw new Error('The notifications mapping is inherited through a YAML merge');
      }
      const used = plans.length || channelEdits || pluginChanges.length ? settingsUsedAnchors(yaml, doc) : new Set();
      const anchors = settingsAnchorShapes(yaml, doc, used);
      settingsApplyProjects(yaml, doc, plans);
      settingsApply(yaml, doc, submission.config, submission.baseline, raw);
      for (const edit of pluginChanges) settingsApplyPluginEdit(yaml, doc, edit);
      settingsCheckAnchorShapes(doc, anchors, settingsAnchorShapes(yaml, doc, used));
      const content = String(doc);
      const saved = settingsParseYAML(yaml, content);
      if (saved.errors.length) {
        const { line, col } = saved.options.lineCounter.linePos(saved.errors[0].pos[0]);
        throw new Error(`The draft produces invalid YAML at line ${line}, column ${col}`);
      }
      settingsCheckYAMLSpellings(yaml, doc, saved, spellings);
      // A literal web key can hide fields supplied by a root merge. Edits to
      // shared anchors can also change these read-only values indirectly.
      const savedWeb = settingsWebYAML(yaml, saved);
      if (settingsWebToken(yaml, saved, savedWeb).tokenFile !== tokenFile) {
        throw new Error('the draft changes the web.token file reference');
      }
      if (!settingsEqualYAML(listenHosts, settingsWebListenHosts(yaml, saved, savedWeb))) {
        throw new Error('the draft changes web.listen_hosts through a YAML merge or alias');
      }
      const resolved = settingsYAMLStringView(yaml, saved, true);
      settingsCheckProjects(expected, resolved?.get('projects') ?? new Map());
      if (plans.length) settingsAssertProjectReferences(submission.config, resolved);
      return { doc, content };
    } catch (e) {
      throw new Error(`this edit cannot be written back into config.yaml (${e.message || e}). Edit the file directly and reload this page.`);
    }
  }

  // config.defaultReworkPrompt (internal/config/defaults.go). applyDefaults
  // injects this stage when the file has no stages.rework key.
  const SETTINGS_REWORK_PROMPT = `Ticket: {{ .Ticket.Title }}

The reviewer requested changes. Their feedback:

{{ plannotatorReview }}

Apply the changes and continue the work.`;

  const SETTINGS_REWORK_TIMEOUT = '30m';

  function settingsParseYAML(yaml, text) {
    const doc = yaml.parseDocument(text, {
      intAsBigInt: true,
      merge: true,
      lineCounter: new yaml.LineCounter(),
      uniqueKeys: (a, b) => a === b || (yaml.isScalar(a) && yaml.isScalar(b) && a.source === b.source),
    });
    // The YAML serializer treats a Scalar with the string value "<<" as a merge key.
    doc.schema.tags = doc.schema.tags.map(tag => tag.tag === 'tag:yaml.org,2002:merge'
      ? { ...tag, identify: value => typeof value === 'symbol' && value.description === '<<' }
      : tag);
    return doc;
  }

  // Go decodes YAML scalars in string fields from their spelling, not their JS type.
  function settingsYAMLScalarText(node) {
    if (typeof node.value === 'symbol' || node.value == null) return node.value;
    if (typeof node.value === 'string') return node.value;
    if (node.tag === 'tag:yaml.org,2002:binary') return new TextDecoder().decode(node.value);
    return node.source;
  }

  function settingsYAMLStringView(yaml, doc, mapAsMap = false) {
    const strings = doc.clone();
    yaml.visit(strings, { Scalar(_key, node) { node.value = settingsYAMLScalarText(node); } });
    return strings.toJS({ mapAsMap });
  }

  function settingsDocumentModel(yaml, doc, readPluginForms) {
    const raw = doc.toJS() || {};
    const strings = settingsYAMLStringView(yaml, doc) || {};
    const web = settingsWebYAML(yaml, doc);
    const model = settingsModel(raw, strings, {
      listenHosts: settingsWebListenHosts(yaml, doc, web),
      ...settingsWebToken(yaml, doc, web),
    });
    model.templates = settingsTemplateTexts(yaml, doc, raw);
    model.pluginEdits = Object.create(null);
    readPluginForms?.(strings);
    return model;
  }

  // Each template's own YAML, comments included. A template that uses an
  // alias from elsewhere in the file is shown resolved.
  function settingsTemplateTexts(yaml, doc, raw) {
    const out = Object.create(null);
    const templates = doc.get('templates', true);
    if (!yaml.isMap(templates)) return out;
    for (const pair of templates.items) {
      const id = settingsYAMLString(yaml, doc, pair.key);
      if (typeof id !== 'string') continue;
      let text;
      try {
        const part = new yaml.Document();
        part.contents = pair.value;
        text = String(part);
      } catch (_) {
        text = yaml.stringify(raw.templates?.[id] ?? {});
      }
      out[id] = text;
    }
    return out;
  }

  function settingsTemplateProblem(yaml, text) {
    const part = yaml.parseDocument(text, { prettyErrors: false });
    if (part.errors.length) return 'the YAML does not parse: ' + part.errors[0].message.split('\n')[0];
    if (!yaml.isMap(part.contents)) return 'a template must be a YAML mapping';
    return '';
  }

  // Replaces templates.<id> with the edited YAML, or removes it.
  function settingsApplyTemplate(yaml, doc, id, text) {
    const templates = doc.get('templates', true);
    if (text === undefined) {
      if (yaml.isMap(templates)) templates.delete(id);
      return;
    }
    const problem = settingsTemplateProblem(yaml, text);
    if (problem) throw new Error(`template ${JSON.stringify(id)}: ${problem}`);
    const part = yaml.parseDocument(text);
    if (templates == null || (yaml.isScalar(templates) && templates.value === null)) doc.set('templates', doc.createNode({}));
    else if (!yaml.isMap(templates)) throw new Error('templates must be a literal YAML mapping');
    doc.setIn(['templates', id], part.contents);
  }

  function settingsYAMLLocation(doc, node) {
    if (!node?.range) return '';
    const { line, col } = doc.options.lineCounter.linePos(node.range[0]);
    return ` at line ${line}, column ${col}`;
  }

  function settingsIntegerValue(raw) {
    if (raw === '') return null;
    if (/^[-+]?0\d+$/.test(raw)) throw new Error('Edit legacy numeric spellings in the file directly, then reload Settings.');
    return /^[-+]?\d+$/.test(raw) ? BigInt(raw) : raw;
  }

  function settingsAssertNumericCompatibility(yaml, doc) {
    yaml.visit(doc, { Scalar(_key, node) {
      if (node.type !== 'PLAIN' && node.tag !== 'tag:yaml.org,2002:int') return;
      const source = node.source || '';
      if (/^[-+]?0\d+$/.test(source) ||
          (typeof node.value === 'number' && Number.isInteger(node.value) && !Number.isSafeInteger(node.value))) {
        throw new Error('This numeric spelling cannot be safely saved in the browser. Edit the file directly, then reload Settings.');
      }
    } });
  }

  function settingsYAMLSpellings(yaml, doc) {
    const spellings = new Map();
    yaml.visit(doc, { Scalar(_key, node) { spellings.set(node, { value: node.value, source: node.source, tag: node.tag }); } });
    return spellings;
  }

  function settingsCheckYAMLSpellings(yaml, doc, saved, spellings) {
    const check = (prior, node) => {
      if (yaml.isCollection(prior)) {
        if (!yaml.isCollection(node) || prior.items.length !== node.items.length) throw new Error('Saving would change the YAML structure');
        prior.items.forEach((item, i) => check(item, node.items[i]));
      } else if (yaml.isPair(prior)) {
        if (settingsYAMLIsMergeKey(yaml, prior.key) !== settingsYAMLIsMergeKey(yaml, node?.key)) {
          throw new Error(`Saving would change a YAML merge key${settingsYAMLLocation(doc, prior.key)}`);
        }
        check(prior.key, node?.key);
        check(prior.value, node?.value);
      } else {
        const original = spellings.get(prior);
        // Go can decode a plain YAML number as its source text in a string field.
        if (original && Object.is(original.value, prior.value) &&
            (!yaml.isScalar(node) || original.source !== node.source || original.tag !== node.tag)) {
          throw new Error(`Saving would change the spelling of an untouched YAML value${settingsYAMLLocation(doc, prior)}`);
        }
      }
    };
    check(doc.contents, saved.contents);
  }

  function settingsUsedAnchors(yaml, doc) {
    const used = new Set();
    yaml.visit(doc, { Alias(_key, node) { used.add(node.source); } });
    return used;
  }

  function settingsAnchorShapes(yaml, doc, used) {
    if (!used.size) return [];
    const shape = node => {
      if (yaml.isScalar(node)) return [node.tag, node.anchor, node.value];
      if (yaml.isPair(node)) return [shape(node.key), shape(node.value)];
      if (yaml.isCollection(node)) return [node.tag, node.anchor, node.items.map(shape)];
      if (yaml.isAlias(node)) return [node.source];
      return node;
    };
    const anchors = [];
    yaml.visit(doc, { Value(_key, node) {
      if (node.anchor && used.has(node.anchor)) anchors.push({ node, shape: shape(node) });
    } });
    return anchors;
  }

  function settingsCheckAnchorShapes(doc, before, after) {
    const changed = before.find(({ shape }, i) => !settingsEqualYAML(shape, after[i]?.shape));
    if (changed) {
      const { node } = changed;
      throw new Error(`The draft changes shared YAML anchor &${node.anchor}${settingsYAMLLocation(doc, node)}`);
    }
  }

  // What settingsNodeFor writes: a bare string, a map, or null to delete the key.
  function settingsPerAgentValue(v) {
    if (!v) return null;
    const by = settingsPerAgentEntries(v);
    if (Object.keys(by).length) return by;
    return v.any.trim() === '' ? null : v.any.trim();
  }

  // Editable text stays as strings so inputs can round-trip without coercion.
  // failure_patterns keeps its three-valued nil / [] / list shape.
  function settingsModel(raw, strings, webConnection) {
    const str = v => (v === undefined || v === null ? '' : String(v));
    const model = {
      general: {},
      environment: Object.create(null),
      agents: Object.create(null),
      stages: Object.create(null),
      pipelines: Object.create(null),
      templates: Object.create(null),
      projects: Object.create(null),
      statuses: (strings.statuses || []).filter(status => status != null && status !== 'human_review'),
      web: { host: str(raw.web?.host), port: str(raw.web?.port), ...webConnection },
      plannotator: {
        binary: str(raw.plannotator?.binary),
        timeout: str(raw.plannotator?.timeout),
        reviews_dir: str(raw.plannotator?.reviews_dir),
      },
      assistant: {
        agent: str(strings.assistant?.agent),
        model: str(raw.assistant?.model),
        effort: str(raw.assistant?.effort),
        workdir: str(raw.assistant?.workdir),
        timeout: str(raw.assistant?.timeout),
        autonomy: str(raw.assistant?.autonomy),
        prompt: str(raw.assistant?.prompt),
        companion: {
          enabled: raw.assistant?.companion?.enabled === true,
          name: str(raw.assistant?.companion?.name) || 'Kotik',
        },
      },
      auto_pick_up: raw.auto_pick_up === undefined || raw.auto_pick_up === null ? true : !!raw.auto_pick_up,
      branchNamingMode: raw.branch_naming?.mode === 'off' ? 'off' : 'slug',
      summary_model: settingsPerAgentModel(strings.summary_model),
      summary_effort: settingsPerAgentModel(strings.summary_effort),
      notifications: {
        // config.applyDefaults: an absent enabled is true.
        enabled: raw.notifications?.enabled === undefined || raw.notifications?.enabled === null
          ? true : !!raw.notifications.enabled,
        timeout: str(raw.notifications?.timeout),
        attempts: str(raw.notifications?.attempts),
        backoff: str(raw.notifications?.backoff),
        default: (strings.notifications?.default || []).filter(name => name != null),
        default_statuses: strings.notifications?.default_statuses == null
          ? null : strings.notifications.default_statuses.filter(name => name != null),
        // Object.create(null) here and on headers below: a channel named after an
        // Object.prototype member is a key like any other, and settingsClone
        // keeps the null prototype.
        channels: Object.create(null),
      },
    };
    for (const [name, ch] of Object.entries(strings.notifications?.channels || {})) {
      model.notifications.channels[name] = settingsNotifChannelModel(ch);
    }
    for (const { key } of SETTINGS_GENERAL_FIELDS) {
      if (key === 'secondary_tickets_dirs') model.general[key] = (raw[key] || []).map(entry => typeof entry === 'string' ? entry : entry?.path).join('\n');
      else model.general[key] = str(key === 'default_agent' ? strings[key] : raw[key]);
    }
    for (const [k, v] of Object.entries(raw.environment || {})) model.environment[k] = str(v);
    for (const [name, agent] of Object.entries(strings.agents || {})) {
      model.agents[name] = {
        binary: str(agent?.binary),
        effort: str(agent?.effort),
        args: (agent?.args || []).map(String).join('\n'),
        failure_patterns: agent?.failure_patterns === undefined || agent?.failure_patterns === null
          ? null
          : agent.failure_patterns.map(String),
      };
    }
    for (const [name, stage] of Object.entries(raw.stages || {})) {
      model.stages[name] = {
        prompt: str(stage?.prompt),
        timeout: str(stage?.timeout),
        model: settingsPerAgentModel(strings.stages?.[name]?.model ?? stage?.model),
        effort: settingsPerAgentModel(strings.stages?.[name]?.effort ?? stage?.effort),
        builtin: false,
      };
    }
    // applyDefaults injects rework when the file declares no stages.rework, and
    // the daemon runs it. Show it, marked, rather than hiding a live stage.
    if (!Object.hasOwn(model.stages, 'rework')) {
      model.stages.rework = {
        prompt: SETTINGS_REWORK_PROMPT,
        timeout: SETTINGS_REWORK_TIMEOUT,
        model: settingsPerAgentModel(undefined),
        effort: settingsPerAgentModel(undefined),
        builtin: true,
      };
    }
    for (const [name, workflow] of Object.entries(strings.pipelines || {})) {
      const steps = Array.isArray(workflow) ? workflow : workflow?.stages;
      if (workflow && !Array.isArray(steps)) {
        model.pipelines[name] = settingsClone(workflow);
        continue;
      }
      model.pipelines[name] = (steps || []).map(s => ({
        stage: str(s?.stage),
        agent: str(s?.agent),
        running_status: str(s?.running_status),
        on_success: str(s?.on_success),
        on_failure: str(s?.on_failure),
        max_retries: str(s?.max_retries) || '0',
      }));
    }
    const projects = Object.entries(strings.projects || {}).sort(([a], [b]) => a.localeCompare(b));
    for (const [name, project] of projects) {
      model.projects[`project:${name}`] = settingsProjectModel(name, project);
    }
    return model;
  }

  function settingsProjectEntry(row) {
    const entry = new Map();
    for (const { key } of SETTINGS_PROJECT_FIELDS) {
      const v = settingsProjectValue(row, key);
      if (key === 'name' || v == null) continue;
      if (key === 'branch_naming.mode') entry.set('branch_naming', new Map([['mode', v]]));
      else entry.set(key, v);
    }
    return entry;
  }

  function settingsExpectedProjects(raw, plans) {
    const projects = new Map(raw ?? []);
    for (const { before } of plans) if (before) projects.delete(before.name);
    for (const { before, after, keys } of plans) {
      if (!after) continue;
      const entry = before ? new Map(raw.get(before.name)) : settingsProjectEntry(after);
      for (const key of keys) {
        if (!key || key === 'name') continue;
        const value = settingsProjectValue(after, key);
        if (key === 'branch_naming.mode') {
          const naming = new Map(entry.get('branch_naming') ?? []);
          if (value == null) naming.delete('mode');
          else naming.set('mode', value);
          entry.set('branch_naming', naming);
        } else if (value == null) entry.delete(key);
        else entry.set(key, value);
      }
      projects.set(after.name, entry);
    }
    return projects;
  }

  function settingsCheckProjects(expected, actual) {
    for (const name of new Set([...expected.keys(), ...actual.keys()])) {
      const before = expected.get(name), after = actual.get(name);
      if (settingsEqualYAML(before, after)) continue;
      const at = `project ${JSON.stringify(name)}`;
      if (Object.prototype.toString.call(before) === '[object Map]' && Object.prototype.toString.call(after) === '[object Map]') {
        const field = [...new Set([...before.keys(), ...after.keys()])].find(key => !settingsEqualYAML(before.get(key), after.get(key)));
        throw new Error(`The draft changes ${at} field ${field} through a YAML merge or alias`);
      }
      throw new Error(`The draft changes ${at} through a YAML merge or alias`);
    }
  }

  function settingsAssertProjectReferences(cfg, saved) {
    for (const project of Object.values(cfg.projects)) {
      const row = saved.get('projects')?.get(project.name);
      const at = `project ${JSON.stringify(project.name)}`;
      for (const [key, group] of [['pipeline', 'pipelines'], ['epic_child_pipeline', 'pipelines'], ['agent', 'agents'], ['notify_channels', 'notifications']]) {
        const wanted = key === 'notify_channels' ? (project[key] || []) : [project[key]].filter(Boolean);
        if (!wanted.length) continue;
        const actual = key === 'notify_channels' ? (row?.get(key) || []).filter(name => name != null) : [row?.get(key)];
        if (!settingsEqualYAML(wanted, actual)) throw new Error(`The ${key} reference shown for ${at} does not match its literal YAML value`);
        const targets = key === 'notify_channels' ? saved.get(group)?.get('channels') : saved.get(group);
        if (wanted.some(name => (key !== 'notify_channels' || name !== SETTINGS_NOTIFY_NONE) && !targets?.has(name))) {
          throw new Error(`The ${key} reference for ${at} has no matching literal key in ${group}`);
        }
      }
    }
  }

  function settingsCheckProjectReplacement(yaml, doc, node, at) {
    if (node) yaml.visit(node, { Value(_key, value) {
      if (value.anchor) throw new Error(`${at}: edit would remove YAML anchor &${value.anchor}${settingsYAMLLocation(doc, value)}`);
    } });
  }

  function settingsYAMLTarget(yaml, doc, node) {
    return yaml.isAlias(node) ? node.resolve(doc) : node;
  }

  function settingsYAMLString(yaml, doc, node) {
    node = settingsYAMLTarget(yaml, doc, node);
    return yaml.isScalar(node) ? settingsYAMLScalarText(node) : undefined;
  }

  // go-yaml resolves ! << as a merge, but the browser serializer may quote it.
  function settingsYAMLIsMergeKey(yaml, key) {
    return yaml.isScalar(key) && key.source === '<<' &&
      (typeof key.value === 'symbol' || (key.tag === '!' && key.type === 'PLAIN'));
  }

  // Keep the winning pairs by Go's string key spelling, before JS can coerce keys
  // such as 1.0 and 1 to the same property. Explicit keys beat merges.
  function settingsYAMLMapping(yaml, doc, node, inheritedOnly = false, seen = new Set()) {
    const out = new Map();
    node = settingsYAMLTarget(yaml, doc, node);
    if (!yaml.isMap(node) || seen.has(node)) return out;
    seen.add(node);
    if (!inheritedOnly) {
      for (const pair of node.items) {
        if (settingsYAMLIsMergeKey(yaml, pair.key)) continue;
        const target = settingsYAMLTarget(yaml, doc, pair.key);
        const key = typeof target?.value === 'symbol' ? target.source : settingsYAMLString(yaml, doc, target);
        if (typeof key === 'string') out.set(key, pair);
      }
    }
    for (const pair of node.items) {
      if (!settingsYAMLIsMergeKey(yaml, pair.key)) continue;
      const source = settingsYAMLTarget(yaml, doc, pair.value);
      for (const merge of yaml.isSeq(source) ? source.items : [source]) {
        for (const [key, inherited] of settingsYAMLMapping(yaml, doc, merge, false, seen)) {
          if (!out.has(key)) out.set(key, inherited);
        }
      }
    }
    return out;
  }

  function settingsWebYAML(yaml, doc) {
    const web = settingsYAMLMapping(yaml, doc, doc.contents).get('web')?.value;
    return settingsYAMLMapping(yaml, doc, web);
  }

  function settingsWebListenHosts(yaml, doc, web) {
    const node = settingsYAMLTarget(yaml, doc, web.get('listen_hosts')?.value);
    if (!node || (yaml.isScalar(node) && node.value === null)) return null;
    // An empty or malformed list is not the default single-host listener.
    return yaml.isSeq(node) ? node.items.map(item => {
      const target = settingsYAMLTarget(yaml, doc, item);
      return typeof target?.value === 'symbol' ? target.source : settingsYAMLString(yaml, doc, target) ?? '';
    }) : [];
  }

  function settingsWebToken(yaml, doc, web) {
    const token = settingsYAMLTarget(yaml, doc, web.get('token')?.value);
    if (yaml.isMap(token) && token.items.length === 1) {
      const [pair] = token.items;
      if (settingsYAMLString(yaml, doc, pair.key) === 'file') {
        return { token: '', tokenFile: settingsYAMLString(yaml, doc, pair.value) ?? null };
      }
    }
    const literal = typeof token?.value === 'symbol' ? token.source : settingsYAMLString(yaml, doc, token);
    return { token: literal ?? '', tokenFile: null };
  }

  function settingsApplyProjects(yaml, doc, plans) {
    if (!plans.length) return;
    const original = doc.get('projects', true);
    if (yaml.isAlias(original)) throw new Error(`The projects mapping is a YAML alias${settingsYAMLLocation(doc, original)}`);
    if (original && !yaml.isMap(original) && (!yaml.isScalar(original) || original.value !== null)) {
      throw new Error('Projects must be a YAML mapping');
    }
    const projects = yaml.isMap(original) ? original : doc.createNode({});
    if (projects !== original) {
      settingsCheckProjectReplacement(yaml, doc, original, 'projects');
      settingsCopyYAMLComments(original, projects);
      doc.set('projects', projects);
    }
    const pairs = new Map(projects.items.map(pair => [settingsYAMLString(yaml, doc, pair.key), pair]));
    for (const { before, after, keys } of plans) {
      if (!before) continue;
      const at = `project ${JSON.stringify(before.name)}`;
      const pair = pairs.get(before.name);
      if (!pair) throw new Error(`${at} is inherited through a YAML merge, with no matching literal key in projects`);
      if (yaml.isAlias(pair.value)) throw new Error(`${at} is declared with a YAML alias${settingsYAMLLocation(doc, pair.value)}`);
      if (!yaml.isMap(pair.value)) throw new Error(`${at} must be a YAML mapping`);
      if (!after) {
        settingsCheckProjectReplacement(yaml, doc, pair, at);
        projects.items.splice(projects.items.indexOf(pair), 1);
        continue;
      }
      for (const key of keys) {
        if (key === 'name') {
          if (!yaml.isScalar(pair.key)) throw new Error(`Cannot rename ${at}: its literal YAML key is an alias${settingsYAMLLocation(doc, pair.key)}`);
          pair.key.value = after.name;
          if (after.name === '<<') pair.key.type = 'QUOTE_DOUBLE';
          delete pair.key.tag;
          continue;
        }
        const path = key.split('.');
        const parent = path.length > 1 ? pair.value.get(path[0], true) : null;
        if (yaml.isAlias(parent)) throw new Error(`${at} field ${path[0]} is a YAML alias${settingsYAMLLocation(doc, parent)}`);
        const node = pair.value.getIn(path, true);
        const value = settingsProjectValue(after, key);
        if (yaml.isSeq(node) && Array.isArray(value)) {
          const items = node.items.map(item => ({ item, text: settingsYAMLString(yaml, doc, item) }));
          node.items = value.map(text => {
            const i = items.findIndex(x => x.text === text);
            return i < 0 ? doc.createNode(text) : items.splice(i, 1)[0].item;
          });
          for (const { item } of items) settingsCheckProjectReplacement(yaml, doc, item, `${at} field ${key}`);
        } else {
          if (value == null) settingsCheckProjectReplacement(yaml, doc, node, `${at} field ${key}`);
          settingsWriteValue(yaml, doc, pair.value, path, value, settingsCopyYAMLComments);
        }
      }
    }
    for (const { before, after } of plans) {
      if (!before) {
        const entry = Object.fromEntries(settingsProjectEntry(after));
        if (entry.branch_naming) entry.branch_naming = Object.fromEntries(entry.branch_naming);
        projects.set(after.name, doc.createNode(entry));
      }
    }
  }

  function settingsCopyYAMLComments(from, to) {
    if (!from) return;
    for (const key of ['comment', 'commentBefore', 'spaceBefore']) if (from[key] !== undefined) to[key] = from[key];
    if (from.flow !== undefined) to.flow = from.flow;
  }

  // Write the changed paths back into the parsed document. An existing scalar is
  // mutated in place so its parsed style survives — a | block prompt stays a |
  // block and keeps its trailing comment.
  function settingsApply(yaml, doc, cfg, baseline, resolved) {
    for (const path of settingsWritePaths(doc, cfg, baseline)) {
      if (path.startsWith('templates.')) {
        const id = path.slice('templates.'.length);
        settingsApplyTemplate(yaml, doc, id, Object.hasOwn(cfg.templates, id) ? cfg.templates[id] : undefined);
        continue;
      }
      if (path === 'secondary_tickets_dirs') {
        settingsApplySecondaryFolders(yaml, doc, path, cfg.general[path], resolved?.get(path));
        continue;
      }
      const { keys, value } = settingsNodeFor(path, cfg);
      if (keys[0] === 'notifications' && keys[1] === 'channels') {
        settingsApplyNotifChannel(yaml, doc, keys[2], value, baseline.notifications.channels[keys[2]], cfg.notifications.channels[keys[2]]?.review);
        continue;
      }
      if (keys[0] === 'agents') {
        const parent = doc.get('agents', true);
        const name = keys[1];
        const pair = yaml.isMap(parent) && parent.items.find(pair => settingsYAMLString(yaml, doc, pair.key) === name);
        if (pair && (!yaml.isScalar(pair.key) || pair.key.value !== name)) {
          throw new Error(`The displayed name ${JSON.stringify(name)} cannot be edited through its literal YAML key${settingsYAMLLocation(doc, pair.key)}`);
        }
      }
      if (value !== null && typeof value === 'object' && !Array.isArray(value)) {
        settingsOpenPath(yaml, doc, doc, keys);
        settingsApplyMap(yaml, doc, keys, value);
      } else settingsWriteValue(yaml, doc, doc, keys, value);
    }
  }

  function settingsApplyPluginEdit(yaml, doc, edit) {
    const { key, value, order } = edit;
    if (edit.issue) throw new Error(edit.issue);
    // Creating a literal mapping over an inherited one hides every sibling.
    // Refuse ambiguous paths instead of writing to a different instance.
    let node = doc.contents;
    for (const part of key) {
      if (yaml.isMap(node)) {
        const pair = settingsYAMLMapping(yaml, doc, node).get(part);
        if (pair && (!node.items.includes(pair) || pair.key.value !== part)) {
          throw new Error(`${settingsPluginPath(edit)} needs a literal YAML key`);
        }
        node = pair?.value;
      } else if (yaml.isSeq(node) && typeof part === 'number') node = node.items[part];
      else if (node == null || (yaml.isScalar(node) && node.value === null)) break;
      else throw new Error(`Unexpected YAML structure at ${settingsPluginPath(edit)}`);
      if (yaml.isAlias(node)) throw new Error(`${settingsPluginPath(edit)} uses a YAML alias`);
    }
    if (order) {
      if (!yaml.isSeq(node)) {
        settingsWriteValue(yaml, doc, doc, key, [], settingsCopyYAMLComments);
        node = doc.getIn(key, true);
      }
      node.items = value.map(i => i == null ? doc.createNode(null) : node.items[i]);
      return;
    }
    settingsWriteValue(yaml, doc, doc, key, value, settingsCopyYAMLComments);
    // Go also recognizes dates and legacy numbers where the browser sees text.
    if (typeof value === 'string') {
      const scalar = doc.getIn(key, true);
      if (!scalar.type || scalar.type === 'PLAIN') scalar.type = 'QUOTE_DOUBLE';
    }
  }

  function settingsApplyNotifChannel(yaml, doc, name, value, baseline, keepReview) {
    const at = `notifications.channels ${JSON.stringify(name)}`;
    if (doc.get('notifications') == null) {
      settingsWriteValue(yaml, doc, doc, ['notifications'], {}, settingsCopyYAMLComments);
    }
    const notifications = doc.get('notifications', true);
    if (!yaml.isMap(notifications)) throw new Error('The notifications section must be a literal YAML mapping');

    // Use the effective map. A new literal channels key would hide merged siblings.
    const channelsPair = settingsYAMLMapping(yaml, doc, notifications).get('channels');
    let channels = settingsYAMLTarget(yaml, doc, channelsPair?.value);
    if (!channels || (yaml.isScalar(channels) && channels.value === null)) {
      const replacement = doc.createNode({});
      settingsCopyYAMLComments(channelsPair?.value, replacement);
      notifications.set('channels', replacement);
      channels = replacement;
    }
    if (!yaml.isMap(channels)) throw new Error('The notification channels must be a YAML mapping');

    const pair = settingsYAMLMapping(yaml, doc, channels).get(name);
    if (value === null) {
      if (!channels.items.includes(pair) || settingsYAMLMapping(yaml, doc, channels, true).has(name)) {
        throw new Error(`${at} cannot be removed because a YAML merge supplies it`);
      }
      channels.items.splice(channels.items.indexOf(pair), 1);
      return;
    }
    if (!pair) { channels.set(name, doc.createNode(value)); return; }
    const channel = settingsYAMLTarget(yaml, doc, pair.value);
    if (!yaml.isMap(channel)) throw new Error(`${at} must be a YAML mapping`);

    const literals = new Map(channel.items.map(pair => [settingsYAMLString(yaml, doc, pair.key), pair]));
    const inherited = settingsYAMLMapping(yaml, doc, channel, true);
    const before = baseline ? settingsNotifChannelValue(baseline) : {};
    // Keep the channel's original with node to preserve YAML types, comments and aliases.
    for (const key of new Set([...Object.keys(before), ...Object.keys(value)])) {
      const draft = Object.hasOwn(value, key) ? value[key] : undefined;
      if (JSON.stringify(before[key]) === JSON.stringify(draft)) continue;
      const literal = literals.get(key);
      // Deleting an override exposes the inherited value. Mask it instead.
      const next = draft ?? (inherited.has(key) ? (key === 'headers' ? {} : '') : undefined);
      if (next === undefined) {
        if (literal) channel.items.splice(channel.items.indexOf(literal), 1);
      } else if (literal) {
        settingsWriteValue(yaml, doc, channel, [literal.key], next, settingsCopyYAMLComments);
      } else {
        channel.set(key, doc.createNode(next));
      }
    }
    // Approval by Telegram users must not follow the channel to another type
    // or to a new channel with the same name.
    if (before.type !== value.type || !keepReview) {
      const review = literals.get('review');
      if (review) channel.items.splice(channel.items.indexOf(review), 1);
      if (inherited.has('review')) channel.set('review', doc.createNode(null));
    }
  }

  function settingsApplySecondaryFolders(yaml, doc, key, draft, entries) {
    const list = doc.get(key, true);
    const direct = yaml.isSeq(list);
    const original = new Map();
    (entries ?? []).forEach((entry, i) => {
      const path = typeof entry === 'string' ? entry : entry?.get('path');
      if (path == null) return;
      if (!original.has(path)) original.set(path, []);
      original.get(path).push(direct ? list.items[i] : entry);
    });
    const items = draft.split('\n').flatMap(line => {
      // Match the displayed path first: a quoted path can intentionally have
      // surrounding whitespace. Trim only when looking for a new path.
      const path = original.has(line) ? line : line.trim();
      if (!path) return [];
      const entry = original.get(path)?.shift();
      if (entry === undefined) return [doc.createNode(path)];
      // An inherited or aliased list gets a literal override, not a change to
      // the shared list that supplied its values.
      return [direct ? entry : doc.createNode(entry)];
    });
    if (direct) list.items = items;
    else {
      const replacement = doc.createNode(items);
      settingsCopyYAMLComments(list, replacement);
      doc.set(key, replacement);
    }
  }

  function settingsWriteValue(yaml, doc, root, keys, value, copyComments) {
    // deleteIn throws when an intermediate key is a null scalar, not a collection.
    if (value === null) { if (root.hasIn(keys)) root.deleteIn(keys); return; }
    settingsOpenPath(yaml, doc, root, keys);
    const node = root.getIn(keys, true);
    if (yaml.isScalar(node) && typeof value !== 'object') {
      if (typeof node.value === 'symbol' || (copyComments && node.tag !== 'tag:yaml.org,2002:str')) delete node.tag;
      node.value = value;
    } else if (copyComments) {
      const replacement = doc.createNode(value);
      copyComments(node, replacement);
      root.setIn(keys, replacement);
    } else root.setIn(keys, value);
  }

  // Write a map (a per-agent model or effort) entry by entry rather than through
  // setIn, which would replace the whole mapping node: that drops the comments
  // inside it, reorders its keys alphabetically, and — when the map carries an
  // anchor another key aliases — leaves the alias dangling, so stringify throws
  // and no save can succeed until the file is fixed by hand.
  function settingsApplyMap(yaml, doc, keys, value) {
    const node = doc.getIn(keys, true);
    if (!node || !yaml.isMap(node)) { doc.setIn(keys, value); return; }
    for (const item of [...node.items]) {
      const key = yaml.isScalar(item.key) ? String(item.key.value) : String(item.key);
      if (!Object.hasOwn(value, key)) doc.deleteIn([...keys, key]);
    }
    for (const [key, v] of Object.entries(value)) {
      const cur = doc.getIn([...keys, key], true);
      if (cur && yaml.isScalar(cur)) cur.value = v;
      else doc.setIn([...keys, key], v);
    }
  }

  // The paths one save writes. A stage the file does not declare — the built-in
  // rework, or one added here — is written whole. Writing only the edited field
  // would create `rework:` with a prompt and no timeout, and a stage with no
  // timeout runs unbounded: internal/process starts the timer only above zero.
  // Editing only its model or effort is the same case, which is why those two
  // trigger it as well.
  function settingsWritePaths(doc, cfg, baseline) {
    const paths = settingsChangedPaths(cfg, baseline);
    const extra = new Set();
    for (const path of paths) {
      const stage = /^stages\.(.+)\.(?:prompt|timeout|model|effort)$/.exec(path);
      if (!stage || doc.hasIn(['stages', stage[1]])) continue;
      extra.add(`stages.${stage[1]}.prompt`);
      extra.add(`stages.${stage[1]}.timeout`);
    }
    for (const path of paths) extra.delete(path);
    return paths.concat([...extra]).sort();
  }

  // setIn cannot descend through a key whose value is null, and `environment:`
  // with every entry commented out parses as exactly that. Replace those with an
  // empty map, which leaves the key and its comment where they already are.
  function settingsOpenPath(yaml, doc, root, keys) {
    for (let i = 1; i < keys.length; i++) {
      const parent = keys.slice(0, i);
      const node = root.getIn(parent, true);
      if (yaml.isScalar(node) && node.value === null) {
        const map = doc.createNode({});
        settingsCopyYAMLComments(node, map);
        root.setIn(parent, map);
      }
    }
  }

  // The document path and the value to write for one flattened path. Values are
  // typed here rather than at the input, so a port stays a number in YAML.
  //
  // Paths, names (except exact agent references), and durations are trimmed.
  // A pasted trailing space survives yaml quoting, so an untrimmed
  // `tickets_dir: "~/org/tickets "` reaches the daemon as a directory that does not
  // exist. Prompts and environment values are left alone: their whitespace can be deliberate.
  function settingsNodeFor(path, cfg) {
    const parts = path.split('.');
    if (path === 'statuses') return { keys: ['statuses'], value: cfg.statuses.slice() };
    if (path === 'auto_pick_up') return { keys: ['auto_pick_up'], value: cfg.auto_pick_up };
    if (path === 'max_concurrent_agents' || path === 'max_concurrent_epic_supervisors') {
      const raw = cfg.general[path].trim();
      // Non-numeric text is written through unchanged so the daemon reports it
      // rather than the client silently dropping the edit.
      return { keys: [path], value: settingsIntegerValue(raw) };
    }
    // Before the general fallthrough below, which reads cfg.general[path]: these
    // two live on the model's top level, not in general.
    if (path === 'summary_model' || path === 'summary_effort') {
      return { keys: [path], value: settingsPerAgentValue(cfg[path]) };
    }
    if (parts.length === 1) {
      const v = path === 'default_agent' ? cfg.general[path] : cfg.general[path].trim();
      return { keys: [path], value: v === '' ? null : v };
    }
    // Before the name/field split below: a channel name can carry dots, and
    // notifications has no per-field paths for one anyway.
    if (path.startsWith('notifications.')) return settingsNotifNodeFor(path, cfg);
    const [group, ...rest] = parts;
    if (group === 'environment') {
      const key = parts.slice(1).join('.');
      return { keys: ['environment', key], value: key in cfg.environment ? cfg.environment[key] : null };
    }
    if (group === 'web') {
      const field = rest[0];
      const v = cfg.web[field].trim();
      if (v === '') return { keys: ['web', field], value: null };
      return { keys: ['web', field], value: field === 'port' ? settingsIntegerValue(v) : v };
    }
    if (group === 'plannotator') {
      const v = cfg.plannotator[rest[0]].trim();
      return { keys: ['plannotator', rest[0]], value: v === '' ? null : v };
    }
    if (group === 'assistant') {
      if (rest[0] === 'companion') {
        const field = rest[1];
        const v = cfg.assistant.companion[field];
        return { keys: ['assistant', 'companion', field], value: field === 'enabled' ? !!v : (v.trim() || null) };
      }
      const field = rest[0];
      // Prompts and exact agent references preserve whitespace.
      const v = field === 'prompt' || field === 'agent' ? cfg.assistant[field] : cfg.assistant[field].trim();
      return { keys: ['assistant', field], value: v === '' ? null : v };
    }
    const name = rest.slice(0, rest.length - 1).join('.');
    const field = rest[rest.length - 1];
    if (group === 'agents') {
      if (field === 'args') {
        const args = cfg.agents[name].args.split('\n').filter(l => l !== '');
        return { keys: ['agents', name, 'args'], value: args.length ? args : null };
      }
      if (field === 'effort') {
        const v = cfg.agents[name].effort.trim();
        return { keys: ['agents', name, 'effort'], value: v === '' ? null : v };
      }
      return { keys: ['agents', name, 'binary'], value: cfg.agents[name].binary.trim() };
    }
    if (group === 'stages') {
      if (field === 'model' || field === 'effort') {
        return { keys: ['stages', name, field], value: settingsPerAgentValue(cfg.stages[name][field]) };
      }
      const v = field === 'timeout' ? cfg.stages[name].timeout.trim() : cfg.stages[name].prompt;
      return { keys: ['stages', name, field], value: v === '' ? null : v };
    }
    throw new Error(`Unknown Settings field: ${path}`);
  }

  // A channel path carries its editable fields, or null to remove the entry.
  function settingsNotifNodeFor(path, cfg) {
    const n = cfg.notifications;
    const field = path.slice('notifications.'.length);
    if (field === 'enabled') return { keys: ['notifications', 'enabled'], value: n.enabled };
    if (field === 'default') {
      return { keys: ['notifications', 'default'], value: n.default.length ? n.default.slice() : null };
    }
    if (field === 'default_statuses') {
      return { keys: ['notifications', 'default_statuses'], value: n.default_statuses == null ? null : n.default_statuses.slice() };
    }
    if (field === 'attempts') {
      const raw = n.attempts.trim();
      // Non-numeric text goes through unchanged, the max_concurrent_agents rule:
      // the daemon reports it rather than the client dropping the edit.
      return { keys: ['notifications', 'attempts'], value: settingsIntegerValue(raw) };
    }
    if (field === 'timeout' || field === 'backoff') {
      const v = n[field].trim();
      return { keys: ['notifications', field], value: v === '' ? null : v };
    }
    const name = field.slice('channels.'.length);
    const ch = n.channels[name];
    return { keys: ['notifications', 'channels', name], value: ch ? settingsNotifChannelValue(ch) : null };
  }

  return { parse, write, templateProblem: settingsTemplateProblem };
}
