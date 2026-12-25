local k = require("kontora")

local checks = { version = 1, fields = {
  { name = "commit", type = "string", required = true },
  { name = "check", type = "string", required = true },
  { name = "url", type = "string", required = true },
} }
local approval = { version = 1, fields = {
  { name = "commit", type = "string", required = true },
  { name = "expires", type = "int", required = true },
  { name = "wait_id", type = "string", required = true },
} }

local function valid_id(id)
  return id and id:match("^[%w._-]+$")
end

local function deploy(input)
  local report, decision = input.bindings.checks, input.bindings.approval
  if not valid_id(input.execution_id) or not valid_id(input.visit_id) or not valid_id(decision.wait_id) then
    error(k.permanent("Expected execution, visit and approval wait IDs"))
  end
  local commit = report.commit
  if (#commit ~= 40 and #commit ~= 64) or not commit:match("^%x+$") or commit ~= decision.commit then
    error(k.permanent("Checks and approval must identify the same full commit SHA"))
  end
  if decision.expires <= os.time() then error(k.permanent("Release approval expired")) end

  -- A retry gets a new invocation ID but keeps the same visit ID.
  local operation = input.execution_id .. ":" .. input.visit_id
  local response = k.http.request {
    provider = "deploy", method = "POST", path = "/deploy",
    headers = { ["Content-Type"] = "application/json", ["Idempotency-Key"] = operation },
    body = k.json.encode { commit = commit, checks = report, approval = decision, operation = operation },
  }
  if response.status < 200 or response.status >= 300 then
    error("Deployment provider returned HTTP " .. response.status)
  end
  if response.body_error then error(response.body_error) end
  return { port = "done" }
end

return k.plugin {
  name = "release", version = "1.0.0", api_version = 2,
  required_features = { "actions", "workflow_bindings", "providers" },
  permissions = { "provider.http:deploy" },
  actions = {{
    name = "deploy", ports = { "done" },
    accepts = { checks = checks, approval = approval },
    run = deploy,
  }},
}
