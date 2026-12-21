local k = require("kontora")
local checks = require("checks")
local views = require("views")

-- Permissions are static. Set the provider origin before packing, then grant
-- the same origin in the board config. The endpoint can include a base path.
local origin = "http://127.0.0.1:8081"

return k.plugin {
  name = "forge-ci",
  version = "1.0.0",
  api_version = 2,
  required_features = { "workflow_inputs", "commands", "views" },
  permissions = {
    "http:" .. origin, "state.read", "state.write",
    "tickets.read", "workflows.read", "runs.read",
  },
  settings = {
    {
      name = "endpoint", type = "string", default = origin,
      doc = "Base URL of the checks API on the granted origin, without a query or fragment.",
      pattern = "^https?://[^/?#@[:space:]]+(/[^?#[:space:]]*)?$",
    },
  },
  waits = {
    {
      mode = "checks", doc = "Wait for checks on the reported delivery commit.",
      inputs = { "delivery.commit" }, ports = { "pass", "fail" },
      default_poll = "1m", probe = checks.probe,
    },
  },
  commands = {
    {
      id = "refresh", label = "Refresh checks", scope = "ticket",
      effects = { "state.write" }, timeout = "10s",
      refusals = { no_report = "This ticket has no reported CI commit" },
      result = { { name = "summary", type = "string", required = true } },
      run = checks.refresh,
    },
  },
  views = {
    { id = "badge", kind = "card_badge", label = "Forge CI", render = views.badge },
    {
      id = "panel", kind = "ticket_panel", label = "Forge CI",
      commands = { "refresh" }, render = views.panel,
    },
    {
      id = "failures", kind = "queue", label = "Failed checks",
      commands = { "refresh" }, render = views.failures,
    },
  },
}
