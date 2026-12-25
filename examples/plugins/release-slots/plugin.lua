local k = require('kontora')
local slots = require('slots')

local function render(input)
  local rows, actions = k.json.array({}), k.json.array({})
  local windows = {east=slots.options('east'), west=slots.options('west')}
  for index, ticket in ipairs(input.tickets) do
    if index > 50 then break end
    rows[index] = { ticket.id, ticket.status }
    for _, region in ipairs({'east', 'west'}) do
      local action = {
        type='form', command='reserve', ticket=ticket.id, row=index,
        label='Reserve ' .. region, preset={region=region},
      }
      if #windows[region] == 0 then
        action.disabled_reason = 'No windows left'
      else
        action.choices = {window=windows[region]}
      end
      table.insert(actions, action)
    end
  end
  return {components={{
    type='table', columns={'Ticket', 'Status'}, rows=rows, actions=actions,
    searchable=true, sortable=true, page_size=10,
  }}}
end

return k.plugin{
  name='release-slots', api_version=2, state_version=1,
  required_features={'state_store', 'views', 'view_controls', 'commands'},
  permissions={'state.read', 'state.write', 'tickets.read'},
  commands={{
    id='reserve', label='Reserve a slot', scope='ticket', effects={'state.write'},
    confirmation='Reserve this slot for one hour?',
    fields={
      {name='region', type='string', enum={'east','west'}, required=true},
      {name='window', type='string', enum={'morning','evening'}, required=true},
    },
    result={{name='slot', type='string'}, {name='reserved', type='bool'}},
    run=slots.reserve,
  }},
  views={{
    id='slots', label='Release slots', kind='page', commands={'reserve'},
    features={'view_controls'}, render=render,
  }},
}
