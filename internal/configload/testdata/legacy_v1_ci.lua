local k = require('kontora')
local job = {name = 'job', type = 'string', required = true}

return k.plugin {
  name = 'builds', version = '3.2', api_version = 1,
  settings = {{name = 'project', type = 'string', required = true, doc = 'Project name'}},
  actions = {{
    name = 'submit', ports = {'queued'}, settings = {job},
    run = function() return {port = 'queued'} end,
  }},
  waits = {{
    mode = 'checks', ports = {'pass', 'fail'}, needs = {'commit'}, settings = {job},
    default_poll = '2m', min_poll = '30s',
    probe = function() return {summary = 'Running'} end,
  }},
  web_views = {{id = 'review', kind = 'human_review_queue', label = 'Review builds'}},
  on = {status_changed = function() end},
}
