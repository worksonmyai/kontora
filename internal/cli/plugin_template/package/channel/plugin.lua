local k = require("kontora")

return k.plugin {
  name = "example-channel",
  api_version = 2,
  channels = {{
    type = "log",
    deliver = function(channel, event)
      k.log.info(event.text)
    end,
  }},
}
