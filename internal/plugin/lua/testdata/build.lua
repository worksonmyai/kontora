local k = require("kontora")
local count = 0

return k.plugin {
  name = "ci",
  version = "1",
  settings = {
    {name = "api_url", type = "string", required = true, doc = "CI endpoint"},
    {name = "policy", type = "string", enum = {"pass", "fail"}, default = "pass"},
    {name = "timeout", type = "duration", default = "5s"},
    {name = "attempts", type = "int", default = 3},
  },
  waits = {
    {
      mode = "build",
      ports = {"pass", "fail"},
      needs = {"commit", "worktree"},
      default_poll = "1m",
      min_poll = "15s",
      settings = {
        {name = "job", type = "string", required = true},
        {name = "ignore", type = "string_list", default = {"nightly", "lint"}},
      },
      probe = function(input)
        count = count + 1
        local job = input.settings.job
        if job == "wait" then return nil end
        if job == "permanent" then error(k.permanent("repository not found")) end
        if job == "retry" then error(k.retry_after("30s", "rate limited")) end
        if job == "error" then error("CI unavailable") end
        if job == "raised table" then error({permanent = true, message = "not trusted"}) end
        if job == "typo" then return {prot = "pass"} end
        if job == "uppercase" then return {PORT = "pass"} end
        if job == "wrong type" then return {summary = 1} end
        if job == "null summary" then return {summary = k.json.null} end
        if job == "cycle" then local t = {}; t.summary = t; return t end
        if job == "unknown port" then return {port = "timeout"} end
        if job == "retry result" then return {retry_after = "250ms"} end
        if job == "bad retry" then return {retry_after = "-1s"} end
        if job == "spin" then while true do end end
        if job == "log" then pcall(k.log.info, "probe") end
        if job == "counter" or job == "log" then return {summary = tostring(count)} end
        if job == "raised null" then error(k.json.null) end
        if job == "raised userdata" then error(newproxy()) end
        if job == "native" then pcall(native_panic) end
        if job == "native coroutine" then coroutine.resume(coroutine.create(native_panic)) end
        if job == "native" or job == "native coroutine" then return {summary = tostring(count)} end
        if job == "caught JSON error" then
          local value = "old"
          local function read() return value end
          assert(not pcall(k.json.decode, "{"))
          value = "new"
          return {summary = read()}
        end
        return {port = job, summary = input.plugin.instance .. " " .. input.commit, output = input.entered_at}
      end,
    },
  },
  channels = {
    {
      type = "post",
      secret = true,
      settings = {{name = "thread", type = "bool", default = false, sensitive = true}},
      deliver = function(channel, event)
        assert(channel.settings.thread == false)
        assert(channel.secret == "token")
        assert(event.ticket == "ticket-1")
        assert(event.at == "2026-01-02T03:04:05Z")
        if event.text == "fail" then error(k.permanent("channel removed")) end
        if event.text == "invalid" then return {} end
        if event.text == "returns error" then return nil, "channel removed" end
        if event.text == "returns nil" then return nil end
      end,
    },
  },
  doctor = function(plugin)
    local url = plugin.settings.api_url
    if url == "bad" then return {{level = "ok", name = "endpoint", details = url}} end
    if url == "empty" then return {} end
    return {{level = "ok", name = "endpoint", detail = url}}
  end,
}
