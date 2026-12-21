local k = require("kontora")

return k.plugin {
  name = "example-wait",
  api_version = 2,
  waits = {{
    mode = "checks",
    ports = { "pass" },
    min_poll = "10s",
    default_poll = "30s",
    probe = function(input)
      if input.poll_count == 0 then
        return { summary = "Checks pending" }
      end
      return { port = "pass", summary = "Checks passed" }
    end,
  }},
}
