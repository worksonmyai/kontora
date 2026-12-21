local k = require("kontora")

return k.plugin {
  name = "example-hook",
  api_version = 2,
  hooks = {{
    id = "guard",
    event = "stage_start",
    on_failure = "pause",
    run = function(input)
      return input.stage ~= "deploy" or input.branch == "main"
    end,
  }},
}
