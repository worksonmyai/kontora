local k = require('kontora')

return k.plugin {
  name = 'example-action',
  version = '1',
  actions = {
    {
      name = 'report',
      ports = { 'done' },
      run = function(input)
        return { port = 'done', summary = 'example action completed' }
      end,
    },
  },
}
