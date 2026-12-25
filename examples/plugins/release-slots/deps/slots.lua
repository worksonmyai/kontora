local k = require('kontora')
local slots = {}

function slots.options(region)
  local available = k.json.array({})
  for _, window in ipairs({'morning', 'evening'}) do
    if not k.state.get(region .. ':' .. window) then
      table.insert(available, window)
    end
  end
  return available
end

function slots.reserve(input)
  local key = input.args.region .. ':' .. input.args.window
  if k.state.get(key) then return {slot=key, reserved=false} end
  k.state.batch({
    {op='set', key=key, value=input.ticket_id, ttl=3600},
    {op='set', key='latest', value=key},
  })
  return {slot=key, reserved=true}
end

return slots
