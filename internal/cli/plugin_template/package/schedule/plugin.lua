local k = require("kontora")

return k.plugin {
  name = "example-schedule",
  api_version = 2,
  permissions = { "state.write" },
  schedules = {{
    id = "heartbeat",
    schedule = "5m",
    run = function(input)
      k.state.set("last_run", input.scheduled_for)
    end,
  }},
}
