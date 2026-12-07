local k = require('kontora')

return k.plugin {
  name = 'status-note',
  version = '1',
  api_version = 1,
  settings = {
    { name = 'automation', type = 'string', required = true },
    { name = 'note_prefix', type = 'string', default = 'Started ' },
  },
  on = {
    status_changed = function(e)
      if e.to ~= 'human_review' then return end
      local ticket = k.tickets.get(e.ticket_id)
      local run = k.automations.run(e.plugin.settings.automation, {
        request_id = e.id,
        input = { ticket_id = ticket.id, title = ticket.title },
      })
      k.tickets.note(ticket.id, e.plugin.settings.note_prefix .. run.id)
    end,
  },
}
