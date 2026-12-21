local k = require("kontora")
-- Only package workers expose this module during load. Bundled and path scripts keep the legacy descriptor.
local packaged = k.credentials ~= nil

local function gh_options(plugin, dir, ...)
  return {
    cmd = {plugin.settings.gh or "gh", ...},
    dir = dir,
    env = {GH_PROMPT_DISABLED = "1", GH_REPO = "", CLICOLOR_FORCE = "0", NO_COLOR = "1"},
  }
end

local function run(...)
  return k.exec(gh_options(...))
end

local function gh_failure(command, result)
  local detail = result.stderr:match("[^\r\n]+")
  return {
    status = tonumber(result.stderr:match("%(HTTP (%d%d%d)%)") or ""),
    message = result.stderr,
    summary = command .. " exited with code " .. result.code .. (detail and ": " .. detail or ""),
  }
end

local function rate_limited(failure)
  local detail = failure.message:lower()
  return detail:find("rate limit", 1, true) or detail:find("abuse detection", 1, true)
end

local function repository_denied(failure)
  return failure.status == 404 or (failure.status == 403 and not rate_limited(failure))
end

local function valid_host(host)
  return type(host) == "string" and host:match("^[%w%.%-]+$")
end

local function valid_name(name)
  return type(name) == "string" and name:match("^[%w_%-]+/[%w_%.%-]+$")
end

local function repository(input)
  local configured = input.settings.repo or ""
  local host, name = configured:match("^([^/]+)/([^/]+/[^/]+)$")
  if packaged then
    if not valid_host(host) or not valid_name(name) or name:match("/%.%.?$") then
      error(k.permanent("GitHub checks require with.repo in HOST/OWNER/REPO format"))
    end
    if input.delivery_repository and configured:lower() ~= input.delivery_repository:lower() then
      error(k.permanent("with.repo must match the delivery pull request repository " .. input.delivery_repository))
    end
    return {host = host, name = name}
  end
  if input.settings.commit_source == "delivery" and (not valid_host(host) or not valid_name(name)) then
    error(k.permanent("with.commit_source: delivery requires with.repo in HOST/OWNER/REPO format"))
  end
  if configured ~= "" then
    name = name or configured
    if not valid_name(name) or (host and not valid_host(host)) then
      error(k.permanent("Invalid with.repo; expected [HOST/]OWNER/REPO."))
    end
    if host then return {host = host, name = name} end
    host = os.getenv("GH_HOST")
    if host and host ~= "" then
      if not valid_host(host) then error(k.permanent("Invalid GH_HOST; expected a GitHub hostname.")) end
      return {host = host, name = name}
    end
  end

  local key = "repo:" .. input.worktree
  local cacheable = input.wait_id and input.wait_id ~= ""
  if cacheable then
    local cached = k.state.get(key)
    if cached and cached.wait_id == input.wait_id and cached.configured == configured then return cached end
  end
  local args = {"repo", "view", "--json", "nameWithOwner,url"}
  if configured ~= "" then args[#args + 1] = configured end
  local result = run(input.plugin, input.worktree, unpack(args))
  if result.code ~= 0 then
    local failure = gh_failure("gh repo view", result)
    if repository_denied(failure) or result.stderr:find("Could not resolve to a Repository with the name", 1, true) then
      error(k.permanent(failure.summary))
    end
    error(failure.summary)
  end
  local ok, repo = pcall(k.json.decode, result.stdout)
  local name, host
  if ok and type(repo) == "table" then
    name = repo.nameWithOwner
    if type(repo.url) == "string" then host = repo.url:match("^https?://([^/]+)/") end
  end
  if not valid_host(host) or not valid_name(name) then
    error(k.permanent("gh repo view returned an unsupported repository name or URL. Set with.repo to HOST/OWNER/REPO."))
  end
  local resolved = {host = host, name = name, wait_id = input.wait_id, configured = configured}
  if cacheable then k.state.set(key, resolved) end
  return resolved
end

local function get(path)
  return k.http.request{provider = "github", path = path, method = "GET"}
end

local api_name = packaged and "GitHub " or "gh api "

local function api(input, repo, suffix, source, ...)
  local path = "repos/" .. repo.name .. suffix
  if not packaged then
    local result = run(input.plugin, input.worktree, "api", "--hostname", repo.host, path, ...)
    if result.code ~= 0 then return nil, gh_failure(source, result) end
    return result.stdout
  end

  local response = get("/" .. path)
  if response.body_error then error(source .. ": " .. response.body_error) end
  if response.status == 200 then return response.body end
  -- Use GitHub's message to classify errors without copying the response into the ticket.
  local ok, body = pcall(k.json.decode, response.body)
  local message = ok and type(body) == "table" and body.message
  return nil, {
    status = response.status,
    message = type(message) == "string" and message or "",
    summary = source .. ": HTTP " .. response.status,
  }
end

local function unknown_sha(failure)
  return failure.status == 422 and failure.message:lower():find("no commit found for sha", 1, true)
end

local function commit_is_missing(input, repo, path, failure)
  if unknown_sha(failure) then return true end
  if failure.status ~= 404 and (failure.status ~= 403 or rate_limited(failure)) then return false end

  -- A 404 or 403 from a checks endpoint does not tell us whether the repository is accessible.
  local _, repo_error = api(input, repo, "", api_name .. "repository " .. repo.name, "--silent")
  if repo_error then
    if repository_denied(repo_error) then error(k.permanent(repo_error.summary)) end
    error(repo_error.summary)
  end
  if failure.status == 403 then return false end
  local _, commit_error = api(input, repo, path, api_name .. "commit " .. input.commit, "--silent")
  if not commit_error then return false end
  if commit_error.status == 404 or unknown_sha(commit_error) then return true end
  error(commit_error.summary)
end

local page_size = 100

local function project_rows(fields, array_error)
  return 'if type == "array" then map(if type == "object" then ' .. fields
    .. ' else error("Expected an object row") end) else error("' .. array_error .. '") end'
end

local run_projection = '(if type == "object" then .check_runs else null end) | '
  .. project_rows("{name,status,conclusion,html_url,details_url,app:.app.slug,job:(.id | tostring)}",
    "Expected check_runs to be an array")
local status_projection = project_rows("{context,state,target_url}", "Expected a top-level array")

local run_statuses = {queued = true, in_progress = true, completed = true, waiting = true, requested = true, pending = true}
local conclusions = {
  action_required = true, cancelled = true, failure = true, neutral = true, skipped = true,
  stale = true, startup_failure = true, success = true, timed_out = true,
}
local status_states = {error = true, failure = true, pending = true, success = true}

local function valid_label(value)
  return type(value) == "string" and value:match("%S")
end

local function read_checks(input, repo)
  local checks = {}
  local path = "/commits/" .. input.commit
  local array_marker = getmetatable(k.json.array({}))

  local function collect(endpoint, query, project, parse)
    local page = 1
    while true do
      local source = api_name .. endpoint:sub(2) .. " page " .. page
      local suffix = path .. endpoint .. "?per_page=" .. page_size .. "&page=" .. page .. query
      local body, failure = api(input, repo, suffix, source, "--jq", project)
      if failure then
        if commit_is_missing(input, repo, path, failure) then
          if #checks > 0 then
            error(source .. ": GitHub reported the commit missing, but an earlier response in this probe returned valid checks.")
          end
          return false
        end
        error(failure.summary)
      end
      local ok, items = pcall(k.json.decode, body)
      if not ok then error("Invalid JSON from " .. source) end
      -- gh projects both endpoints to arrays to stay within the stdout limit. HTTP returns the original JSON.
      if packaged and endpoint == "/check-runs" then
        items = type(items) == "table" and items.check_runs
      end
      if getmetatable(items) ~= array_marker then
        error((packaged and "Expected an array from " or "Expected an array in projected output from ") .. source)
      end
      for i, item in ipairs(items) do
        local row = source .. " row " .. i
        if type(item) ~= "table" or getmetatable(item) == array_marker then error("Expected an object from " .. row) end
        local check = parse(item, row)
        if check then checks[#checks + 1] = check end
      end
      if #items < page_size then return true end
      page = page + 1
    end
  end

  local runs = collect("/check-runs", "&filter=latest", run_projection, function(run, row)
    if not valid_label(run.name) then error("Invalid name from " .. row) end
    if not run_statuses[run.status] then error("Invalid status from " .. row) end
    local running = run.status ~= "completed"
    local conclusion = run.conclusion
    if running then
      if conclusion ~= nil and conclusion ~= k.json.null then
        error("Invalid conclusion from " .. row)
      end
    elseif not conclusions[conclusion] then
      error("Invalid conclusion from " .. row)
    end
    return {
      name = run.name,
      state = conclusion,
      running = running,
      url = type(run.details_url) == "string" and run.details_url or run.html_url,
      job = run.app == "github-actions" and run.job or nil,
    }
  end)
  if not runs then return checks end

  local seen = {}
  collect("/statuses", "", status_projection, function(status, row)
    if not valid_label(status.context) then error("Invalid context from " .. row) end
    if not status_states[status.state] then error("Invalid state from " .. row) end
    -- GitHub returns newest statuses first. Older reports for the same context are superseded.
    if not seen[status.context] then
      seen[status.context] = true
      return {name = status.context, state = status.state, running = status.state == "pending", url = status.target_url}
    end
  end)
  return checks
end

local output_limit = 16 * 1024

local function failure_list(failed, budget)
  local lines = {}
  for _, check in ipairs(failed) do
    local url = type(check.url) == "string" and check.url ~= "" and (" " .. check.url) or ""
    lines[#lines + 1] = "- " .. check.name .. " (" .. tostring(check.state) .. ")" .. url
  end
  local output = table.concat(lines, "\n")
  if #output <= budget then return output, false end

  local marker = "... %d more failed checks omitted"
  local reserve = #string.format(marker, #lines)
  local bytes = 0
  for i, line in ipairs(lines) do
    if bytes + #line + 1 + reserve > budget then
      lines[i] = string.format(marker, #lines - i + 1)
      return table.concat(lines, "\n", 1, i), true
    end
    bytes = bytes + #line + 1
  end
end

local function failure_output(input, repo, failed, budget)
  local output, truncated = failure_list(failed, budget)
  if packaged or truncated then return output end
  local jobs = {}
  for _, check in ipairs(failed) do
    if type(check.job) == "string" and check.job:match("^%d+$") then jobs[#jobs + 1] = check end
  end

  local log_deadline = os.time() + 5
  for i, check in ipairs(jobs) do
    local remaining = log_deadline - os.time()
    local call_remaining = k.remaining_time()
    -- k.exec can wait two seconds for cleanup after a timeout.
    if call_remaining then remaining = math.min(remaining, call_remaining - 3) end
    local timeout_ms = math.floor(remaining * 1000)
    if timeout_ms <= 0 then break end
    local header = "\n\nFailed steps: " .. check.name .. "\n"
    local share = math.floor((budget - #output) / (#jobs - i + 1)) - #header
    if share > 0 then
      local options = gh_options(input.plugin, input.worktree, "run", "view", "--repo", repo.host .. "/" .. repo.name,
        "--job", check.job, "--log-failed")
      options.stdout_tail = share
      options.timeout = string.format("%dms", timeout_ms)
      local ok, result = pcall(k.exec, options)
      local logs = ok and result.code == 0 and result.stdout or "GitHub Actions logs unavailable."
      if logs ~= "" and #logs <= share then output = output .. header .. logs end
    end
  end
  return output
end

local function probe(input)
  if packaged and (not input.commit or (#input.commit ~= 40 and #input.commit ~= 64) or not input.commit:match("^%x+$")) then
    error(k.permanent("Bind commit or delivery.commit to supply a frozen commit ID"))
  end
  if not input.commit or not input.commit:match("^%x+$") then error("Expected a frozen commit ID") end
  local repo = repository(input)
  local checks = read_checks(input, repo)
  if #checks == 0 then
    local policy = input.settings.no_checks
    return {port = policy ~= "wait" and policy or nil, summary = "No checks for " .. input.commit}
  end

  local ignore, failed = {}, {}
  local running, total = 0, 0
  for _, name in ipairs(input.settings.ignore or {}) do ignore[name] = true end
  for _, check in ipairs(checks) do
    if not ignore[check.name] then
      total = total + 1
      if check.running then
        running = running + 1
      elseif check.state ~= "success" and check.state ~= "neutral" and check.state ~= "skipped" then
        failed[#failed + 1] = check
      end
    end
  end
  if running > 0 then return {summary = string.format("%d of %d checks running", running, total)} end
  local outputs
  if packaged and total > 0 then
    outputs = {ci = {{name = "GitHub checks", sha = input.commit, status = #failed == 0 and "passed" or "failed",
      url = "https://" .. repo.host .. "/" .. repo.name .. "/commit/" .. input.commit}}}
  end
  if #failed == 0 then return {port = "pass", summary = "No failures among non-ignored checks", outputs = outputs} end
  local summary = string.format("%d of %d checks failed", #failed, total)
  return {port = "fail", summary = summary, outputs = outputs, output = failure_output(input, repo, failed, output_limit - #summary - 1)}
end

local function doctor(plugin)
  if packaged then
    local response = get("/rate_limit")
    local ok = response.status == 200 and not response.body_error
    return {{level = ok and "ok" or "fail", name = "GitHub API",
      detail = response.body_error or "GET /rate_limit: HTTP " .. response.status}}
  end
  local ok, version = pcall(run, plugin, nil, "--version")
  if not ok or version.code ~= 0 then
    local detail = ok and gh_failure("gh --version", version).summary or tostring(version)
    return {{level = "fail", name = "gh executable", detail = detail}}
  end
  local auth_ok, auth = pcall(run, plugin, nil, "auth", "status")
  local authenticated = auth_ok and auth.code == 0
  return {
    {level = "ok", name = "gh executable", detail = version.stdout:match("[^\r\n]+") or "gh --version succeeded"},
    {level = authenticated and "ok" or "fail", name = "gh auth status",
      detail = authenticated and "GitHub CLI authentication is valid" or "GitHub CLI authentication failed; check gh auth status"},
  }
end

local descriptor = {
  name = "github",
  version = "1",
  waits = {{
    mode = "checks",
    doc = "Wait for GitHub checks on a commit frozen at entry. Push that commit to the target repository before entering this wait.",
    ports = {"pass", "fail"},
    default_poll = "2m",
    min_poll = "30s",
    settings = {
      {name = "ignore", type = "string_list", doc = "Exclude check run names and commit status contexts by exact, case-sensitive match."},
      {name = "no_checks", type = "string", enum = {"wait", "pass", "fail"}, default = "wait",
        doc = "What to do if the result is valid and empty, or GitHub reports the frozen commit missing before returning any valid rows."
          .. " If GitHub reports the commit missing after a valid row, the probe retries."
          .. " If all rows in a valid nonempty result are ignored, the wait passes."},
    },
    probe = probe,
  }},
  doctor = doctor,
}

local checks = descriptor.waits[1]
if packaged then
  descriptor.api_version = 2
  descriptor.required_features = {"workflow_inputs", "providers"}
  descriptor.permissions = {"provider.http:github"}
  checks.inputs = {"commit", "delivery.commit"}
  table.insert(checks.settings, 1, {name = "repo", type = "string", required = true,
    pattern = "^[a-zA-Z0-9.-]+/[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+$",
    doc = "GitHub repository in HOST/OWNER/REPO format. Bind commit or delivery.commit on the wait."
      .. " If delivery.commit comes from a pull request, use the pull request's repository."})
else
  descriptor.settings = {{name = "gh", type = "string", default = "gh", doc = "Path to the GitHub CLI"}}
  checks.needs = {"worktree", "commit"}
  table.insert(checks.settings, 1, {name = "repo", type = "string",
    doc = "GitHub repository in [HOST/]OWNER/REPO format. If unset, gh repo view selects a repository from the worktree. Kontora caches the result for this wait. Set repo if you push elsewhere."})
  table.insert(checks.settings, 1, {name = "commit_source", type = "string", enum = {"worktree", "delivery"}, default = "worktree",
    doc = "Freeze worktree HEAD, or select the preceding executable's saved delivery commit. Delivery requires an explicit HOST/OWNER/REPO."})
end
return k.plugin(descriptor)
