local k = require('kontora')

return k.plugin {
  name = 'example-channel',
  version = '1',
  channels = {
    {
      type = 'log',
      deliver = function(channel, event)
        k.log.info(event.text)
      end,
    },
  },
}
