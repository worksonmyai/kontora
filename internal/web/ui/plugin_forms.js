import { pluginRequest } from './plugin_commands.js';

// The catalog describes a type. Only config.yaml identifies the instances of
// that type, including two nodes in the same workflow with different settings.
function targets(config) {
  const uses = [];
  const add = (kind, id, label, keys, source) => uses.push({ kind, id, label, keys: [...keys, 'with'], values: source?.with });
  for (const [name, plugin] of Object.entries(config.plugins || {})) {
    add('plugin', name, name, ['plugins', name], plugin);
  }
  for (const [name, channel] of Object.entries(config.notifications?.channels || {})) {
    if (typeof channel?.type === 'string' && channel.type.includes('/')) add('channel', channel.type, name, ['notifications', 'channels', name], channel);
  }
  for (const [name, workflow] of Object.entries(config.pipelines || {})) {
    if (!Array.isArray(workflow?.nodes)) continue;
    workflow.nodes.forEach((node, i) => {
      if (['action', 'wait'].includes(node?.type) && typeof node.mode === 'string' && node.mode.includes('/')) {
        add(node.type, node.mode, `${name} / ${node.id}`, ['pipelines', name, 'nodes', i], node);
      }
    });
  }
  return uses;
}

function sensitive(field) {
  return field.sensitive || field.type === 'credential' || field.fields?.some(sensitive) || !!(field.items && sensitive(field.items));
}

function fieldNode(field, saved, inherited = false, index) {
  const secret = inherited || sensitive(field);
  if (field.type === 'bool' && typeof saved === 'string') saved = saved.toLowerCase();
  if (field.type === 'int' && /^(?:0x[0-9a-f]+|0o[0-7]+)$/i.test(saved)) saved = String(BigInt(saved));
  const node = { field, saved, secret, index };
  const initial = saved ?? (secret || field.required ? undefined : field.default);
  if (field.type === 'object') {
    node.children = field.fields.map(child => fieldNode(child, own(initial, child.name), secret));
  } else if (field.type === 'list' || field.type === 'string_list') {
    node.item = field.items || { type: 'string' };
    node.children = Array.isArray(initial) ? initial.map((value, i) => fieldNode(node.item, value, secret, i)) : [];
  } else node.text = saved == null ? '' : String(saved);
  if (node.children && saved == null) node.fallback = initial;
  return node;
}

function own(object, key) {
  return object != null && Object.hasOwn(object, key) ? object[key] : undefined;
}

function fieldHelp({ field, secret }) {
  const limits = [];
  for (const [key, unit] of [['', ''], ['_length', ' characters'], ['_items', ' items']]) {
    if (field['min' + key] != null) limits.push(`Minimum ${field['min' + key]}${unit}.`);
    if (field['max' + key] != null) limits.push(`Maximum ${field['max' + key]}${unit}.`);
  }
  if (!secret && field.pattern) limits.push('Pattern: ' + field.pattern);
  if (!secret && field.default != null) limits.push('Default: ' + JSON.stringify(field.default));
  if (field.type === 'credential') limits.push('Enter the credential name, not its value.');
  if (field.type === 'duration') limits.push('Use a duration such as 30m or 1h30m.');
  return [field.doc, ...limits].filter(Boolean).join(' ');
}

function orderChanged({ children, saved, fallback }) {
  return children.length !== (saved ?? fallback ?? []).length || children.some((child, i) => child.index !== i);
}

function hasEdits(node) {
  if (node.unset || node.added || node.badInput) return true;
  if (!node.children) return node.changed && node.text !== String(node.saved ?? '');
  return (node.item && orderChanged(node)) || node.children.some(hasEdits);
}

function changes(node, key, out, copyDefault = false) {
  const { field, saved, text, secret, fallback } = node;
  // The daemon applies an object or list default only when the whole field is absent.
  // Once a child changes, include the other values from that default in the diff and YAML.
  if (fallback && !hasEdits(node)) return;
  const copy = !!fallback || (copyDefault && saved != null);
  const edit = (value, issue = '', order = false) => {
    let before = node.children ? 'Configured' : saved;
    if (order) before = copy ? `Default: ${(saved ?? fallback).length}` : saved?.length;
    else if (copy && (node.children || value === saved)) before = '(default)';
    out.push({ key, value, issue, order, secret, before: secret ? undefined : before });
  };
  if (node.unset) return edit(null);
  if (node.item && (copy || node.added || orderChanged(node))) {
    // Only items from the file have YAML nodes to move with their comments.
    const order = node.children.map(child => copy ? null : child.index);
    const issue = order.length < field.min_items ? `Add at least ${field.min_items} items.`
      : order.length > field.max_items ? `Use at most ${field.max_items} items.` : '';
    edit(order, issue, true);
  }
  if (node.children) {
    const start = out.length;
    node.children.forEach((child, i) => changes(child, [...key, node.item ? i : child.field.name], out, copy));
    if ((node.added || copy) && field.type === 'object' && out.slice(start).every(edit => edit.value === null)) edit({});
    return;
  }
  if (node.badInput) return edit(text, 'Enter a whole number.');
  if (!hasEdits(node)) {
    if (copy) edit(saved);
    return;
  }
  if (text === '' && !node.added && !field.required && node.index === undefined && (field.type !== 'string' || field.enum)) return edit(null);
  let value = text;
  let issue = '';
  if (field.type === 'int') {
    value = Number(text);
    if (!/^[+-]?\d+$/.test(text) || !Number.isSafeInteger(value)) issue = 'Enter a whole number.';
    else if (value < field.min) issue = `Enter at least ${field.min}.`;
    else if (value > field.max) issue = `Enter at most ${field.max}.`;
  } else if (field.type === 'bool') {
    value = text === 'true';
    if (text === '') issue = 'Choose true or false.';
  } else if (field.type === 'duration' && (node.invalidDuration || !text)) {
    issue = 'Enter a duration such as 30m.';
  } else if (field.type === 'credential' && !/^[A-Za-z_][A-Za-z0-9_]*$/.test(text)) {
    issue = 'Enter a credential name.';
  } else if (field.type === 'string') {
    if ([...text].length < field.min_length) issue = `Enter at least ${field.min_length} characters.`;
    if ([...text].length > field.max_length) issue = `Enter at most ${field.max_length} characters.`;
  }
  edit(value, issue);
}

function renderInput(node, attrs, esc) {
  const { field, secret, saved, text } = node;
  const choices = field.type === 'bool' ? ['true', 'false'] : !secret && field.enum;
  const placeholder = secret && node.changed ? 'Replacement entered' : secret && saved != null ? 'Set. Leave blank to keep.'
    : !secret && field.default != null ? `Default: ${field.default}` : field.required ? 'Required' : 'Not set';
  if (choices?.length) {
    return `<select ${attrs}><option value="">${esc(placeholder)}</option>${choices.map(choice =>
      `<option value="${esc(choice)}"${!secret && text === choice ? ' selected' : ''}>${esc(choice)}</option>`).join('')}</select>`;
  }
  if (!secret && field.type === 'string' && text.includes('\n')) {
    return `<textarea ${attrs} rows="3">\n${esc(text)}</textarea>`;
  }
  const type = secret ? 'password' : field.type === 'int' ? 'number' : 'text';
  const bounds = type === 'number' ? ['min', 'max'].filter(key => field[key] != null).map(key => ` ${key}="${esc(field[key])}"`).join('') : '';
  return `<input ${attrs} type="${type}"${bounds} autocomplete="${secret ? 'new-password' : 'off'}" placeholder="${esc(placeholder)}" value="${secret ? '' : esc(text)}">`;
}

export function pluginForms() {
  // x-html replaces the subtree when a dependency changes. Keep keystrokes in
  // the controls and the Settings diff. Rebuild only when the form shape changes.
  let uses = [], forms = [], groups = [], controls = [];
  let sequence = 0, listener;

  // Only names and help text enter the searchable Settings catalog. The
  // delegated handlers resolve numeric tokens to the private draft values.
  function publish(app) {
    controls = [];
    app.pluginFormSections = groups.map(({ kind, id, label, keys, roots }) => {
      const rows = [];
      function visit(root, node, key, name, parent, index) {
        const token = controls.push({ root, node, parent, index, key }) - 1;
        rows.push({ token, key, name, help: fieldHelp(node) });
        if (!node.unset) node.children?.forEach((child, i) => visit(root, child, [...key, node.item ? i : child.field.name],
          name + (node.item ? `[${i + 1}]` : '.' + child.field.name), node, i));
      }
      for (const root of roots) visit(root, root, root.key, root.field.name);
      return { kind, id, label, keys, rows };
    });
  }

  function render(app, { token, key, name, help }) {
    const esc = value => app._escapeHtml(value);
    const { node, parent } = controls[token];
    const { field, children } = node;
    const id = app.settingsFieldID(key);
    const button = (action, label) => `<button type="button" class="settings-button" data-plugin-setting="${token}" data-edit="${action}" aria-label="${esc(label + ' ' + name)}">${esc(label)}</button>`;
    const attrs = `id="${id}" data-plugin-setting="${token}" aria-describedby="${id}-help" aria-required="${!!field.required}" class="settings-input"`;
    const actions = [];
    if (parent?.item) actions.push(button('remove', 'Remove'));
    else if (!field.required && node.saved != null) actions.push(button('unset', node.unset ? 'Restore' : 'Unset'));
    if (node.item && !node.unset) actions.push(button('add', 'Add item'));
    const label = children || node.unset ? `<span class="settings-label" id="${id}" tabindex="-1">${esc(name)}</span>`
      : `<label class="settings-label" for="${id}">${esc(name)}</label>`;
    return `<div class="settings-row">
      <div class="flex flex-col gap-1">${label}<code class="settings-key">${esc(field.type)}${field.required ? ' · required' : ''}</code>
        <span id="${id}-help" class="settings-help">${esc(help)}</span></div>
      <div class="${children ? 'settings-remaining-inline' : 'settings-remaining-value'}">${node.unset ? '<span class="settings-help">Will be removed</span>' : children ? '' : renderInput(node, attrs, esc)}${actions.join('')}</div>
    </div>`;
  }

  function onEdit(app, event) {
    const el = event.target.closest?.('[data-plugin-setting]');
    if (!el?.closest('#settings-view [data-plugin-forms]') || app.settingsEditsLocked() || app.currentView !== 'settings') return;
    const action = el.dataset.edit;
    if (event.type !== (action ? 'click' : 'input')) return;
    if (action === 'retry') return void app.pluginFormsLoad();
    const control = controls[el.dataset.pluginSetting];
    if (!control) return;
    const { root, node, parent, index, key } = control;
    if (action === 'add') {
      const child = fieldNode(node.item, undefined, node.secret);
      child.added = true;
      node.children.push(child);
    } else if (action === 'remove') parent.children.splice(index, 1);
    else if (action === 'unset') node.unset = !node.unset;
    else {
      node.text = el.value;
      node.changed = !node.secret || el.value !== '';
      node.badInput = el.validity?.badInput;
      node.invalidDuration = node.field.type === 'duration' && !app.settingsDurationValid(el.value);
    }
    const edits = [];
    changes(root, root.key, edits);
    const id = JSON.stringify(root.key);
    if (edits.length) app.settingsConfig.pluginEdits[id] = edits;
    else delete app.settingsConfig.pluginEdits[id];
    if (action) {
      publish(app);
      const target = action === 'add' ? [...key, node.children.length - 1] : action === 'remove' ? key.slice(0, -1) : key;
      app.$nextTick?.(() => document.getElementById(app.settingsFieldID(target))?.focus());
    }
  }

  return {
    pluginFormSections: [],
    pluginFormsMessage: '',
    pluginFormsLoading: false,

    pluginFormsInit() {
      if (listener || !globalThis.document?.addEventListener) return;
      listener = event => onEdit(this, event);
      document.addEventListener('input', listener);
      document.addEventListener('click', listener);
    },

    pluginFormsDestroy() {
      ++sequence;
      if (!listener) return;
      document.removeEventListener('input', listener);
      document.removeEventListener('click', listener);
      listener = null;
    },

    pluginFormsRead(config) {
      uses = targets(config);
    },

    async pluginFormsLoad() {
      if (Object.keys(this.settingsConfig?.pluginEdits || {}).length) return;
      const seq = ++sequence;
      forms = [];
      this.pluginFormsMessage = '';
      this.pluginFormsLoading = uses.length > 0 && this.currentView === 'settings';
      this.pluginFormsReset();
      if (!this.pluginFormsLoading) return;
      try {
        const catalog = await pluginRequest('catalog');
        if (sequence !== seq || this.currentView !== 'settings') return;
        if (catalog.forms != null && !Array.isArray(catalog.forms)) throw new Error('Invalid plugin catalog.');
        forms = catalog.forms || [];
        this.pluginFormsReset();
      } catch (error) {
        if (sequence !== seq || this.currentView !== 'settings') return;
        forms = [];
        this.pluginFormsMessage = `Could not load plugin settings. ${error.message}`;
      } finally {
        if (sequence === seq) this.pluginFormsLoading = false;
      }
    },

    pluginFormsReset() {
      groups = [];
      for (const use of uses) {
        const form = forms.find(f => f.kind === use.kind && f.id === use.id);
        if (!form?.fields?.length) continue;
        const roots = form.fields.map(field => ({ ...fieldNode(field, own(use.values, field.name)), key: [...use.keys, field.name] }));
        groups.push({ ...use, roots });
      }
      publish(this);
    },

    pluginFormsGroups() {
      return this.pluginFormSections.filter(group => group.kind !== 'channel' || this.settingsConfig.notifications.channels[group.keys[2]]?.type === group.id);
    },

    pluginFormsMarkup() {
      if (!this.settingsConfig) return '';
      const esc = value => this._escapeHtml(value);
      if (this.pluginFormsLoading) return '<p class="settings-help" role="status">Loading plugin settings…</p>';
      if (this.pluginFormsMessage) return `<div data-plugin-forms class="settings-remaining-inline"><p role="alert" class="settings-help">${esc(this.pluginFormsMessage)}</p><button type="button" data-plugin-setting data-edit="retry" class="settings-button">Retry</button></div>`;
      const cards = this.pluginFormsGroups().map(group => `<section class="settings-panel" aria-label="${esc(group.kind + ' ' + group.label)}">
        <header class="settings-card-head"><div><h2 class="settings-technical">${esc(group.label)}</h2><p class="settings-key">${esc(group.keys.join('.'))}</p></div>
          <span class="settings-chip">${esc(group.kind)}${group.kind === 'plugin' ? '' : ' · ' + esc(group.id)}</span></header>
        ${group.rows.map(row => render(this, row)).join('')}
      </section>`);
      return cards.length ? `<div class="settings-remaining [overflow-wrap:anywhere]" data-plugin-forms><h2 class="settings-label">Plugin settings</h2>${cards.join('')}</div>` : '';
    },
  };
}
