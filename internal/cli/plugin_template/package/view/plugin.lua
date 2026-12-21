local k = require("kontora")

return k.plugin {
  name = "example-view",
  api_version = 2,
  views = {{
    id = "report",
    label = "Report",
    kind = "page",
    render = function(input)
      return { components = { { type = "text", text = "No checks yet" } } }
    end,
  }},
}
