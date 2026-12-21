local k = require("kontora")
local checks = {}

function checks.summary(check)
  return check.name .. " " .. check.status .. " " .. check.sha
end

local function fetch(input, sha)
  if type(sha) ~= "string" or (#sha ~= 40 and #sha ~= 64) or not sha:match("^%x+$") then
    error(k.permanent("Expected a full delivery commit SHA"))
  end
  local response = k.http.request {
    provider = "ci", path = "/checks/" .. sha, method = "GET", timeout = "5s",
  }
  if response.status ~= 200 then error("Forge CI returned HTTP " .. response.status) end
  if response.body_error then error(response.body_error) end

  local data = k.json.decode(response.body)
  if type(data) ~= "table" or type(data.name) ~= "string" or #data.name > 128
      or not data.name:match("^[%w][%w ._/-]*$") then
    error("Expected a check name")
  end
  if data.status ~= "pending" and data.status ~= "passed" and data.status ~= "failed" then
    error("Unknown check status")
  end
  if type(data.url) ~= "string" or not data.url:match("^https://[%w.-]+/[%w._/-]+$") then
    error("Expected an HTTPS build link")
  end

  -- This is a live display cache. Only the daemon can accept workflow outputs.
  local check = { name = data.name, status = data.status, url = data.url, sha = sha }
  k.state.update("checks", function(latest)
    latest = latest or {}
    latest[input.ticket_id] = check
    return latest
  end)
  return check
end

function checks.probe(input)
  local check = fetch(input, input.commit)
  local summary = checks.summary(check)
  if check.status == "pending" then return { summary = summary } end
  local result = { port = "fail", summary = summary, outputs = { ci = { check } } }
  if check.status == "passed" then
    result.port = "pass"
    result.data = { commit = check.sha, check = check.name, url = check.url }
  end
  return result
end

function checks.explain(input)
  local passed = input.snapshot
  local summary = passed.check .. " passed for commit " .. passed.commit .. "."
  if input.args.detail then return summary .. " Build: " .. passed.url end
  return summary
end

local function reported_commit(rows)
  if type(rows) ~= "table" then return end
  for i = #rows, 1, -1 do
    local row = rows[i]
    local ci = row.outputs and row.outputs.ci
    if ci and ci[1] and (not row.run_outcome or row.run_outcome == "complete") then
      return ci[1].sha
    end
  end
end

-- Refresh can also run on tickets that predate this installation. Never
-- substitute the current checkout or an unrelated commit for a CI report.
local function refresh_commit(input)
  local target = { id = input.ticket_id }
  local graph = k.workflows.get(target).graph_execution
  local wait = graph and graph.wait
  if wait and wait.kind == input.plugin.name .. "/checks" then return wait.required_commit end

  local history = k.workflows.history(target)
  local sha = reported_commit(history.transitions)
  if sha then return sha end
  local previous = history.previous_executions
  if type(previous) ~= "table" then previous = {} end
  for i = #previous, 1, -1 do
    sha = reported_commit(previous[i].transitions)
    if sha then return sha end
  end
  return reported_commit(k.runs.list(target))
end

function checks.refresh(input)
  local sha = refresh_commit(input)
  if not sha then return k.refuse("no_report") end
  return { summary = checks.summary(fetch(input, sha)) }
end

return checks
