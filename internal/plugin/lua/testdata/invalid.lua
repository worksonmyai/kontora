local k = require("kontora")
local function noop() end
local setting = {name = "job", type = "string"}
local wait = {mode = "build", ports = {"pass", "fail"}, default_poll = "1m", probe = noop}
local channel = {type = "post", deliver = noop}
local plugin = {name = "ci", waits = {wait}, channels = {channel}, settings = {setting}}

local mistakes = {
  name = function() plugin.name = nil end,
  slash = function() wait.mode = "ci/build" end,
  empty_mode = function() wait.mode = "" end,
  duplicate_type = function() channel.type = wait.mode end,
  empty_port = function() wait.ports[2] = "" end,
  duplicate_port = function() wait.ports[2] = "pass" end,
  timeout_port = function() wait.ports[2] = "timeout" end,
  released_port = function() wait.ports[2] = "released" end,
  missing_probe = function() wait.probe = nil end,
  wrong_deliver = function() channel.deliver = true end,
  need = function() wait.needs = {"branch"} end,
  poll = function() wait.default_poll = "0s" end,
  min_poll = function() wait.min_poll = "2m" end,
  wrong_settings = function() plugin.settings = {job = setting} end,
  setting_name = function() setting.name = "" end,
  setting_type = function() setting.type = "number" end,
  duplicate_setting = function() plugin.settings[2] = setting end,
  bad_flag = function() setting.required = "true" end,
  unknown_option = function() setting.requireds = true end,
  wrong_enum = function() setting.type = "bool"; setting.enum = {} end,
  enum_default = function() setting.enum = {"lint"}; setting.default = "test" end,
  bad_bool = function() setting.type = "bool"; setting.default = 1 end,
  bad_int = function() setting.type = "int"; setting.default = 1.5 end,
  bad_duration = function() setting.type = "duration"; setting.default = "tomorrow" end,
  bad_list = function() setting.type = "string_list"; setting.default = {true} end,
  sparse_list = function() setting.type = "string_list"; setting.default = {[2] = "lint"} end,
}

mistakes[case]()
return k.plugin(plugin)
