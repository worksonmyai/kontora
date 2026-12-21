local k = require("kontora")

local function list(input)
  local rows = k.json.array({})
  for i, ticket in ipairs(input.tickets) do
    rows[i] = { ticket.id, ticket.title }
  end
  return { components = {
    { type = "table", columns = { "ID", "Title" }, rows = rows },
    { type = "button", command = "scan", label = "Check readiness" },
  } }
end

local function details(input)
  local ticket = input.tickets[1]
  return { components = {
    { type = "section", label = "Release review", children = {
      { type = "key_value", label = "Status", value = ticket.status },
      { type = "text", text = "A readiness scan does not approve a release." },
    } },
  } }
end

-- Bind readiness to a dedicated GET-only provider. A step may be repeated.
local function readiness(input)
  local check = input.checkpoint and input.checkpoint.next or 1
  local response = k.http.request {
    provider = "readiness", method = "GET", path = "/checks/" .. check,
  }
  assert(response.status == 200, "Readiness check unavailable")
  if k.json.decode(response.body).ready ~= true then
    return { result = "Not ready" }
  end
  if check == 1 then
    return { checkpoint = { next = 2 }, progress = "1 of 2 checks passed" }
  end
  return { result = "Ready" }
end

return k.plugin {
  name = "example-application",
  api_version = 2,
  required_features = { "view_queries", "view_controls", "rich_views", "jobs" },
  permissions = { "tickets.read", "jobs.run", "provider.http:readiness" },
  views = {
    {
      id = "list", kind = "page", label = "Releases", toolbar = true,
      query = {
        filters = { "text", "project", "status" },
        sort = { "title", "created_at" }, page_size = 2,
      },
      features = { "view_controls" }, commands = { "scan" }, render = list,
    },
    {
      id = "details", kind = "ticket_tab", label = "Release",
      features = { "rich_views" }, render = details,
    },
  },
  commands = {{
    id = "scan", scope = "board", label = "Check readiness",
    confirmation = "Run both readiness checks?", job = "readiness",
  }},
  jobs = {{ name = "readiness", step = readiness }},
}
