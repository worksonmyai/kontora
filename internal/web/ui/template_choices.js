// Which templates a surface offers, and in what order. New ticket, the
// command palette and Continue work all list templates through here, so a
// template that one of them hides is hidden by all of them.

export const RECENT_TEMPLATE_LIMIT = 5;
const RECENT_GROUP = 'Recent';

// Recent templates are kept per board, because two boards can define the
// same template ID for different work. Only IDs are stored, never values.
export function recentTemplatesKey(config) {
  return 'kontora-recent-templates:' + (config?.tickets_dir || '');
}

export function loadRecentTemplates(config, storage = globalThis.localStorage) {
  try {
    const ids = JSON.parse(storage?.getItem(recentTemplatesKey(config)));
    return Array.isArray(ids) ? ids.filter(id => typeof id === 'string' && id).slice(0, RECENT_TEMPLATE_LIMIT) : [];
  } catch (_) {
    return [];
  }
}

export function rememberTemplate(config, id, storage = globalThis.localStorage) {
  if (typeof id !== 'string' || !id) return loadRecentTemplates(config, storage);
  const ids = [id, ...loadRecentTemplates(config, storage).filter(other => other !== id)].slice(0, RECENT_TEMPLATE_LIMIT);
  try { storage?.setItem(recentTemplatesKey(config), JSON.stringify(ids)); } catch (_) { /* Browser storage is optional. */ }
  return ids;
}

// A scoped template is offered only where the target project is known and
// allowed. With no project yet, every template is offered; the daemon
// checks the project again once it resolves the target.
export function templateAllowsProject(template, project) {
  if (!template?.projects?.length || project === undefined) return true;
  return !!project && template.projects.includes(project);
}

// templateChoices filters by follow-up source and project, then lists the
// board's recent templates first and the rest by group, in config order. keep names
// a template that stays listed even when the filter would drop it, so a
// selection never disappears from under the user.
export function templateChoices(templates, { source = '', project, recent = [], keep = '' } = {}) {
  const eligible = (templates || []).filter(t => t.id === keep ||
    ((!source || t.sources?.includes(source)) && templateAllowsProject(t, project)));
  const rank = new Map(recent.map((id, i) => [id, i]));
  return eligible.map(t => ({ ...t, choiceGroup: rank.has(t.id) ? RECENT_GROUP : (t.group || '') }))
    .sort((a, b) => {
      const ra = rank.get(a.id) ?? Infinity, rb = rank.get(b.id) ?? Infinity;
      if (ra !== rb) return ra - rb;
      if (a.choiceGroup === b.choiceGroup) return 0;
      return !a.choiceGroup ? 1 : !b.choiceGroup ? -1 : a.choiceGroup.localeCompare(b.choiceGroup);
    });
}

// templateGroups splits ordered choices into headed runs. Ungrouped
// templates have an empty label.
export function templateGroups(choices) {
  const groups = [];
  for (const choice of choices) {
    const last = groups.at(-1);
    if (last && last.label === choice.choiceGroup) last.items.push(choice);
    else groups.push({ label: choice.choiceGroup, items: [choice] });
  }
  return groups;
}
