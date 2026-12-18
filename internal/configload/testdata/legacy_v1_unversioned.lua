return require('kontora').plugin {
  name = 'messenger', version = '1',
  channels = {{
    type = 'chat', settings = {{name = 'room', type = 'string', default = 'general'}},
    deliver = function() end,
  }},
}
