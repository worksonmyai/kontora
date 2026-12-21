local k = require("kontora")
local priority = "triage/priority"

return k.plugin {
  name = "triage", version = "1.0.0", api_version = 2,
  required_features = { "ticket_fields", "commands" },
  permissions = { "tickets.read", "tickets.fields.read:" .. priority },
  ticket_fields = {{
    name = "priority", type = "string", label = "Priority",
    enum = { "low", "normal", "high", "urgent" },
    filterable = true, sortable = true,
  }},
  commands = {{
    id = "next", label = "Find a high or urgent draft", scope = "board",
    result = {
      { name = "total", type = "int", required = true },
      { name = "ticket", type = "string" },
      { name = "priority", type = "string" },
    },
    run = function()
      local page = k.tickets.query {
        source = "primary", column = "open", limit = 1,
        fields = { priority },
        field_filters = {{ key = priority, ["in"] = { "high", "urgent" } }},
        field_sort = { key = priority, desc = true },
      }
      local first = page.tickets[1]
      if not first then return { total = 0 } end
      return { total = page.total, ticket = first.id, priority = first.fields[priority] }
    end,
  }},
}
