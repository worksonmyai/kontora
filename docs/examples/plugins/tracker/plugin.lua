local k = require("kontora")

local title = { name = "title", type = "string", required = true, max_length = 200 }
local status = { name = "status", type = "string", required = true, enum = { "open", "closed" } }
local rank = { name = "rank", type = "int" }

local function current(id)
  local ok, found = pcall(k.records.get, { collection = "issues", id = id })
  if ok then return found end
  if found.code ~= "not_found" then error(found) end
end

-- Read first, so a new request can settle an earlier one that ended "uncertain".
local function publish(input)
  local issue = input.args
  local prior = current(issue.id)
  local links = {}
  for _, id in ipairs { issue.ticket or "", issue.related or "" } do
    if id ~= "" then
      local ticket = k.tickets.get { id = id, source = "primary" }
      table.insert(links, { id = id, source = "primary", revision = ticket.revision })
    end
  end
  local saved = k.records.put {
    collection = "issues", id = issue.id, request_id = input.request_id,
    create = not prior or nil, revision = prior and prior.revision,
    data = { title = issue.title, status = issue.status, rank = issue.rank, sync_note = "manual" },
    link = #links > 0 and links or nil,
  }
  return { id = saved.id, created = prior == nil }
end

return k.plugin {
  name = "issue-tracker", version = "1.0.0", api_version = 2,
  required_features = { "collections", "commands" },
  permissions = { "records.read:issues", "records.write:issues", "tickets.read" },
  collections = {{
    id = "issues", version = 1,
    fields = { title, status, rank, { name = "sync_note", type = "string" } },
    -- Other packages never see sync_note.
    exports = {{ version = 1, fields = { title, status, rank } }},
  }},
  commands = {{
    id = "publish", label = "Publish an issue", scope = "board",
    fields = {
      { name = "id", type = "string", required = true },
      title, status, rank,
      { name = "ticket", type = "string", doc = "Ticket to associate" },
      { name = "related", type = "string", doc = "Second ticket to associate" },
    },
    result = {{ name = "id", type = "string" }, { name = "created", type = "bool" }},
    run = publish,
  }},
}
