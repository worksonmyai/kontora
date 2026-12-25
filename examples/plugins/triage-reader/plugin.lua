local k = require("kontora")

return k.plugin {
  name = "triage-reader", version = "1.0.0", api_version = 2,
  required_features = { "collections", "commands" },
  permissions = { "records.read:issues", "tickets.read" },
  -- Copy the owner's exported contract. The operator binds this alias to it.
  collection_reads = {
    issues = {
      version = 1,
      fields = {
        { name = "title", type = "string", required = true, max_length = 200 },
        { name = "status", type = "string", required = true, enum = { "open", "closed" } },
        { name = "rank", type = "int" },
      },
    },
  },
  commands = {{
    id = "next", label = "Show the next open issue", scope = "board",
    fields = {{ name = "ticket", type = "string", doc = "Only issues for this ticket" }},
    result = {
      { name = "total", type = "int", required = true },
      { name = "id", type = "string" },
      { name = "title", type = "string" },
    },
    run = function(input)
      local page = k.records.query {
        collection = "issues", limit = 1, ticket = input.args.ticket,
        filters = {{ key = "status", equals = "open" }},
        sort = { key = "rank" },
      }
      local first = page.records[1]
      if not first then return { total = 0 } end
      return { total = page.total, id = first.id, title = first.data.title }
    end,
  }},
}
