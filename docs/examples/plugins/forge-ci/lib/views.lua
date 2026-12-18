local k = require("kontora")
local checks = require("checks")
local views = {}
local tones = { passed = "ok", failed = "error", pending = "warn" }

local function badge(id, check)
  return { type = "badge", ticket = id, text = checks.summary(check), tone = tones[check.status] }
end

function views.badge(input)
  local latest = k.state.get("checks") or {}
  local cards = k.json.array({})
  for _, ticket in ipairs(input.tickets) do
    local check = latest[ticket.id]
    if check then table.insert(cards, badge(ticket.id, check)) end
  end
  return { components = cards }
end

function views.panel(input)
  local id = input.tickets[1].id
  local latest = k.state.get("checks") or {}
  local check = latest[id]
  local panel = {}
  if check then
    table.insert(panel, badge(id, check))
    table.insert(panel, { type = "link", label = "Open build", url = check.url })
  else
    table.insert(panel, { type = "text", text = "No checks cached for this ticket." })
  end
  table.insert(panel, { type = "button", command = "refresh", ticket = id, label = "Refresh checks" })
  return { components = panel }
end

function views.failures(input)
  local latest = k.state.get("checks") or {}
  local failures = k.json.array({})
  for _, ticket in ipairs(input.tickets) do
    local check = latest[ticket.id]
    if check and check.status == "failed" then
      table.insert(failures, {
        type = "ticket_list", tickets = { ticket.id }, text = checks.summary(check), tone = "error",
      })
    end
  end
  return { components = failures }
end

return views
