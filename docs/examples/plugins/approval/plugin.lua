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

local function pending(commit)
  return "Awaiting release approval for " .. commit
end

local function probe(input)
  local commit = input.bindings.checks.commit
  if input.wait_id == "" or input.execution_id == "" or input.ticket_id == "" then
    error(k.permanent("Approval requires a workflow wait"))
  end
  local snapshot = k.state.get(input.ticket_id)
  if not snapshot or snapshot.wait_id ~= input.wait_id then
    k.state.set(input.ticket_id, {
      execution_id = input.execution_id, wait_id = input.wait_id, commit = commit,
    })
  elseif snapshot.execution_id ~= input.execution_id or snapshot.commit ~= commit then
    error(k.permanent("The commit or execution changed for this approval wait"))
  elseif snapshot.expires and snapshot.expires > os.time() then
    return { port = "approved", data = {
      commit = commit, expires = snapshot.expires, wait_id = input.wait_id,
    } }
  end
  return { summary = pending(commit) }
end

local function approve(input)
  local workflow = k.workflows.waits { id = input.ticket_id }
  local wait = workflow.wait
  if workflow.revision ~= input.revision or type(wait) ~= "table" or wait.id ~= input.args.wait_id
      or wait.kind ~= input.plugin.name .. "/approve" or wait.phase ~= "pending"
      or wait.disarmed or wait.probe_summary ~= pending(input.args.commit) then
    return k.refuse("stale")
  end

  local expires = os.time() + k.duration("1h")
  k.state.update(input.ticket_id, function(snapshot)
    if not snapshot or snapshot.wait_id ~= wait.id or snapshot.execution_id ~= workflow.execution_id
        or snapshot.commit ~= input.args.commit then
      error(k.permanent("The approval snapshot does not match the inspected wait"))
    end
    snapshot.expires = expires
    return snapshot
  end)
  return { commit = input.args.commit, expires = expires, wait_id = wait.id }
end

return k.plugin {
  name = "approval", version = "1.0.0", api_version = 2,
  required_features = { "waits", "workflow_bindings", "commands" },
  permissions = { "workflows.read", "state.read", "state.write" },
  waits = {{
    mode = "approve", ports = { "approved" }, default_poll = "1m",
    accepts = { checks = checks }, produces = { approved = approval },
    probe = probe,
  }},
  commands = {{
    id = "approve-release", label = "Approve release", scope = "ticket",
    fields = {
      { name = "wait_id", type = "string", required = true },
      { name = "commit", type = "string", required = true },
    },
    confirmation = "Approve the commit in the current wait summary for one hour?",
    effects = { "Record approval for the next probe" },
    refusals = { stale = "Inspect the current approval wait before confirming" },
    result = approval.fields, run = approve,
  }},
}
