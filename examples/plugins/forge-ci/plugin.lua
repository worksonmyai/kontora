local k = require("kontora")
local checks = require("checks")
local views = require("views")

local passed = { version = 1, fields = {
  { name = "commit", type = "string", required = true },
  { name = "check", type = "string", required = true },
  { name = "url", type = "string", required = true },
} }

-- Copy this directory to dev/forge-ci under plugins_dir or use the package
-- path from `kontora plugin install`. Bind the provider in the board config:
--
-- plugins:
--   forge:
--     package: dev/forge-ci
--     grants: [state.read, state.write, tickets.read, workflows.read, runs.read]
--     providers:
--       http:
--         ci:
--           origin: https://ci.example.org
--           methods: [GET]
--           credential: FORGE_CI_TOKEN
--
-- The daemon reads FORGE_CI_TOKEN from its environment and sends the token
-- as a Bearer credential on GET /checks/<commit>. Omit credential for an
-- unauthenticated provider. Change providers in the config without repacking.

return k.plugin {
  name = "forge-ci",
  version = "1.0.0",
  api_version = 2,
  required_features = {
    "workflow_inputs", "workflow_bindings", "commands", "views", "providers", "plugin_events", "plugin_tools",
  },
  permissions = {
    "provider.http:ci", "state.read", "state.write",
    "tickets.read", "workflows.read", "runs.read", "events.subscribe:build",
  },
  topics = {
    build = { version = 1, fields = {
      { name = "commit", type = "string", required = true },
      { name = "status", type = "string", required = true, enum = { "pending", "passed", "failed" } },
    } },
  },
  subscriptions = {{
    id = "notify", topic = "build", durable = true,
    handle = function(input)
      -- Only the probe updates the check cache and returns a workflow result.
      k.state.set("last_notification", input.event.id)
    end,
  }},
  waits = {
    {
      mode = "checks", doc = "Wait for checks on the reported delivery commit.",
      inputs = { "delivery.commit" }, ports = { "pass", "fail" },
      produces = { pass = passed },
      default_poll = "1m", probe = checks.probe,
    },
  },
  tools = {
    {
      id = "explain", label = "Explain CI",
      description = "Show the check and commit the workflow accepted. Set detail to include the build URL.",
      fields = { { name = "detail", type = "bool", doc = "Include the build URL." } },
      snapshot = passed, run = checks.explain,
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
