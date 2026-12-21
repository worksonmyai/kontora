local k = require("kontora")

return k.plugin {
  name = "example-command",
  api_version = 2,
  commands = {{
    id = "greet",
    label = "Say hello",
    scope = "board",
    fields = { { name = "name", type = "string", required = true } },
    result = { { name = "message", type = "string", required = true } },
    run = function(input)
      return { message = "Hello, " .. input.args.name }
    end,
  }},
}
