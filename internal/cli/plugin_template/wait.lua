local k = require('kontora')

return k.plugin {
  name = 'example-wait',
  version = '1',
  waits = {
    {
      mode = 'check',
      ports = { 'pass' },
      default_poll = '1m',
      min_poll = '10s',
      probe = function(input)
        return { port = 'pass', summary = 'example check passed' }
      end,
    },
  },
}
