import { readFileSync } from 'node:fs';

const source = readFileSync(new URL('../../pluginwire/testdata/release_controls.json', import.meta.url), 'utf8');

export function releaseControls(ticket, kind = 'ticket_panel') {
  const { fields, components } = JSON.parse(source);
  const command = { id: 'release/deploy', label: 'Deploy', scope: 'ticket', confirmation: 'Start deployment?', fields };
  const view = { id: 'release/builds', label: 'Builds', kind, features: ['view_controls'], commands: [command.id] };
  const table = components[0];
  for (const action of table.actions) Object.assign(action, { ticket, command: command.id });
  return { command, view, table, model: { components, target_revisions: { [ticket]: 'ticket-' + ticket } } };
}
