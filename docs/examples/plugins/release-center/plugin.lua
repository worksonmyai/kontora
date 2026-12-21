local k = require("kontora")

-- Configure the installed package on the owning board. Use a dedicated
-- provider whose reads are safe to repeat after an interrupted step.
-- plugins:
--   releases:
--     package: <path from kontora plugin install>
--     grants: [tickets.read, jobs.run]
--     providers:
--       http:
--         readiness:
--           origin: https://readiness.example.org
--           methods: [GET]

local function list(input)
  local rows = k.json.array({})
  for i, ticket in ipairs(input.tickets) do
    rows[i] = { ticket.id, ticket.title, ticket.status }
  end
  return { components = {
    { type = "table", columns = { "ID", "Title", "Status" }, rows = rows },
    { type = "button", command = "scan", label = "Scan readiness" },
  } }
end

local function details(input)
  local ticket = input.tickets[1]
  return { components = {
    { type = "section", label = "Release review", children = {
      { type = "key_value", label = "Status", value = ticket.status },
      { type = "key_value", label = "Pipeline", value = ticket.pipeline ~= "" and ticket.pipeline or "None" },
      { type = "text", text = "Check Jobs for board readiness. A passing scan does not approve or deploy this ticket." },
    } },
  } }
end

local function readiness(input)
  -- Retries can increase the attempt number without advancing the checkpoint.
  local response = k.http.request {
    provider = "readiness", method = "GET", timeout = "5s",
    path = input.checkpoint and "/checks/2" or "/checks/1",
  }
  if response.status ~= 200 or response.body_error then error("Readiness check unavailable") end
  local check = k.json.decode(response.body)
  if type(check) ~= "table" or type(check.ready) ~= "boolean" then error("Expected a boolean ready field") end

  if not input.checkpoint then
    return { checkpoint = { first_ready = check.ready }, progress = "Checked 1 of 2" }
  end
  if input.checkpoint.first_ready == true and check.ready then return { result = "Ready" } end
  return { result = "Not ready" }
end

return k.plugin {
  name = "release-center",
  version = "1.0.0",
  api_version = 2,
  required_features = { "views", "view_queries", "view_controls", "rich_views", "commands", "jobs", "providers" },
  permissions = { "tickets.read", "jobs.run", "provider.http:readiness" },
  views = {
    {
      id = "list", kind = "page", label = "Release Center", toolbar = true,
      query = { filters = { "text", "project", "status" }, sort = { "title", "created_at" }, page_size = 2 },
      features = { "view_controls" }, commands = { "scan" }, render = list,
    },
    { id = "details", kind = "ticket_tab", label = "Release", features = { "rich_views" }, render = details },
  },
  commands = {
    { id = "scan", label = "Scan readiness", scope = "board", job = "readiness",
      confirmation = "Run both readiness checks for the board? This will not approve or deploy a release." },
  },
  jobs = { { name = "readiness", step = readiness } },
}
