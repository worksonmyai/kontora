local k = require('kontora')

return k.plugin {
  name = 'modules',
  waits = {{
    mode = 'build', default_poll = '1s',
    probe = function(input)
      assert(type(input.plugin.settings) == 'table')
      local job = input.settings.job
      if job == 'decode' then return {output = k.json.encode(k.json.decode(input.settings.payload))} end
      if job == 'object' then return {output = k.json.encode({})} end
      if job == 'array' then return {output = k.json.encode(k.json.array({}))} end
      if job == 'null' then return {output = k.json.encode({x = k.json.null})} end
      if job == 'null identity' then
        local parsed = k.json.decode('{"field":null}')
        assert(parsed.field ~= nil and parsed.field == k.json.null)
        return {output = k.json.encode(parsed)}
      end
      if job == 'non JSON' then k.json.encode({function() end}) end
      if job == 'mixed keys' then k.json.encode({1, x = true}) end
      if job == 'array holes' then k.json.encode({1, [3] = 2}) end
      if job == 'duration' then return {summary = tostring(k.duration('2m250ms'))} end
      if job == 'bad duration' then k.duration('30') end
      if job == 'array attributes' then k.log.info('attributes', {'entry'}) end
      k.log.debug('debug', {attempt = 3, locations = {'one', 'two'}})
      k.log.info('info', {ok = true})
      k.log.warn('warn')
      k.log.error('error')
      print('printed', 42, true)
    end,
  }},
}
