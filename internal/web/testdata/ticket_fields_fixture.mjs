export async function installTicketFields(page) {
  const schema = 'schema:1';
  const fields = {};
  for (const [name, type, choices] of [['priority', 'string', ['low', 'normal', 'high', 'urgent']], ['flag', 'bool'], ['count', 'int'], ['text', 'string']]) {
    fields['triage/' + name] = { name, type, enum: choices, identity: 'triage', version: 1,
      filterable: true, sortable: true, label: name[0].toUpperCase() + name.slice(1) };
  }
  Object.assign(page.fixture.config, { ticket_fields: fields, ticket_field_revision: schema });
  const states = new Map();
  await page.route(/\/api\/tickets\/[^/]+\/fields(?:\?.*)?$/, async route => {
    const request = route.request();
    const id = new URL(request.url()).pathname.split('/').at(-2);
    if (!states.has(id)) states.set(id, { schema_revision: schema, field_revision: 'fields:1', fields: {} });
    const state = states.get(id);
    if (request.method() === 'PUT') {
      const patch = request.postDataJSON();
      if (patch.field_revision !== state.field_revision || patch.schema_revision !== state.schema_revision) {
        page.fixture.expectedHTTPFailures.push(request.url());
        return route.fulfill({ status: 409, json: { error: 'Ticket fields changed. Reload before editing.' } });
      }
      Object.assign(state.fields, patch.set);
      for (const key of patch.unset || []) delete state.fields[key];
      state.field_revision += ':next';
    }
    await route.fulfill({ json: state });
  });
  return states;
}
