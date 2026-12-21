local k = require("kontora")
local checks = {}

local running = { queued = true, in_progress = true, waiting = true, requested = true, pending = true }
local conclusions = {
  success = "passed", neutral = "passed", skipped = "passed",
  action_required = "failed", cancelled = "failed", failure = "failed", stale = "failed",
  startup_failure = "failed", timed_out = "failed",
}
local states = { success = "passed", pending = "pending", error = "failed", failure = "failed" }

local function run_result(run)
  if run.status == "completed" then return conclusions[run.conclusion] end
  if running[run.status] and (run.conclusion == nil or run.conclusion == k.json.null) then
    return "pending"
  end
end

local function valid(row, label, sha, head)
  return type(row) == "table" and type(row[label]) == "string" and row[label]:find("%S")
    and (row[sha] == nil or row[sha] == head)
end

-- GitHub defaults to the latest check runs. Don't merge different jobs just
-- because they share a display name. Statuses instead include the history of
-- each context, newest first. Only the first status for a context counts.
function checks.aggregate(head, data, statuses)
  local array = getmetatable(k.json.array({}))
  local runs = type(data) == "table" and data.check_runs
  if getmetatable(runs) ~= array or getmetatable(statuses) ~= array
      or data.total_count ~= #runs or #runs > 100 or #statuses >= 100 then
    return "incomplete"
  end
  local counts = { passed = 0, pending = 0, failed = 0 }
  for _, run in ipairs(runs) do
    if not valid(run, "name", "head_sha", head) then return "incomplete" end
    local result = run_result(run)
    if not result then return "incomplete" end
    counts[result] = counts[result] + 1
  end
  local seen = {}
  for _, status in ipairs(statuses) do
    if not valid(status, "context", "sha", head) then return "incomplete" end
    local result = states[status.state]
    if not result then return "incomplete" end
    local key = status.context:lower()
    if not seen[key] then
      seen[key] = true
      counts[result] = counts[result] + 1
    end
  end
  for _, result in ipairs({ "failed", "pending", "passed" }) do
    if counts[result] > 0 then return result, counts end
  end
  return "no checks"
end

return checks
