local k = require("kontora")

return k.plugin {
  name = "example-action",
  api_version = 2,
  actions = {{
    name = "report",
    ports = { "done" },
    inputs = { "commit" },
    run = function(input)
      return { port = "done", summary = input.commit or "No commit supplied" }
    end,
  }},
}
