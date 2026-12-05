local k = require("kontora")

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

local function command_error(command, result)
  local detail = result.stderr:match("[^\r\n]+")
  return command .. " exited with code " .. result.code .. (detail and ": " .. detail or "")
end

local function http_status(result)
  return result.stderr:match("%(HTTP (%d%d%d)%)")
end

local function rate_limited(result)
  local detail = result.stderr:lower()
  return detail:find("rate limit", 1, true) or detail:find("abuse detection", 1, true)
end

local function repository_denied(result)
  local status = http_status(result)
  return status == "404" or (status == "403" and not rate_limited(result))
end

local function valid_host(host)
  return type(host) == "string" and host:match("^[%w%.%-]+$")
end

local function valid_name(name)
  return type(name) == "string" and name:match("^[%w_%-]+/[%w_%.%-]+$")
end

local function repository(input)
  local configured = input.settings.repo or ""
  if configured ~= "" then
    local host, name = configured:match("^([^/]+)/([^/]+/[^/]+)$")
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
    local message = command_error("gh repo view", result)
    if repository_denied(result) or result.stderr:find("Could not resolve to a Repository with the name", 1, true) then
      error(k.permanent(message))
    end
    error(message)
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

local function api(input, repo, suffix, ...)
  return run(input.plugin, input.worktree, "api", "--hostname", repo.host, "repos/" .. repo.name .. suffix, ...)
end

local function unknown_sha(result)
  return http_status(result) == "422" and result.stderr:lower():find("no commit found for sha", 1, true)
end

local function commit_is_missing(input, repo, path, result)
  if unknown_sha(result) then return true end
  local status = http_status(result)
  if status ~= "404" and (status ~= "403" or rate_limited(result)) then return false end

  -- A 404 or 403 from a checks endpoint does not tell us whether the repository is accessible.
  local info = api(input, repo, "", "--silent")
  if info.code ~= 0 then
    local message = command_error("gh api repository " .. repo.name, info)
    if repository_denied(info) then error(k.permanent(message)) end
    error(message)
  end
  if status == "403" then return false end
  local commit = api(input, repo, path, "--silent")
  if commit.code == 0 then return false end
  if http_status(commit) == "404" or unknown_sha(commit) then return true end
  error(command_error("gh api commit " .. input.commit, commit))
end

local page_size = 100

local function each_page(input, repo, path, endpoint, query, project, add)
  local page = 1
  while true do
    -- Keep the projection in gh: k.exec captures only the first 1 MiB of stdout by default.
    local result = api(input, repo, path .. endpoint .. "?per_page=" .. page_size .. "&page=" .. page .. query,
      "--jq", project)
    if result.code ~= 0 then
      if commit_is_missing(input, repo, path, result) then return false end
      error(command_error("gh api " .. endpoint:sub(2), result))
    end
    local items = k.json.decode(result.stdout)
    if type(items) ~= "table" then error("Expected a list from gh api " .. endpoint:sub(2)) end
    for _, item in ipairs(items) do add(item) end
    if #items < page_size then return true end
    page = page + 1
  end
end

local function read_checks(input, repo)
  local checks = {}
  local path = "/commits/" .. input.commit
  local runs = each_page(input, repo, path, "/check-runs", "&filter=latest",
    ".check_runs | map({name,status,conclusion,html_url,details_url,app:.app.slug,job:(.id | tostring)})",
    function(run)
      checks[#checks + 1] = {
        name = run.name,
        state = run.conclusion,
        running = run.status ~= "completed",
        url = type(run.details_url) == "string" and run.details_url or run.html_url,
        job = run.app == "github-actions" and run.job or nil,
      }
    end)
  if not runs then return {} end

  local seen = {}
  local statuses = each_page(input, repo, path, "/statuses", "", "map({context,state,target_url})", function(status)
    -- GitHub returns newest statuses first. Older reports for the same context are superseded.
    if not seen[status.context] then
      seen[status.context] = true
      checks[#checks + 1] = {
        name = status.context, state = status.state, running = status.state == "pending", url = status.target_url,
      }
    end
  end)
  if not statuses then return {} end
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
  if truncated then return output end
  local jobs = {}
  for _, check in ipairs(failed) do
    if type(check.job) == "string" and check.job:match("^%d+$") then jobs[#jobs + 1] = check end
  end

  -- Log requests are optional. Limit the time they add to a known failure.
  local log_deadline = os.time() + 5
  for i, check in ipairs(jobs) do
    local remaining = log_deadline - os.time()
    if remaining <= 0 then break end
    local header = "\n\nFailed steps: " .. check.name .. "\n"
    local share = math.floor((budget - #output) / (#jobs - i + 1)) - #header
    if share > 0 then
      local options = gh_options(input.plugin, input.worktree, "run", "view", "--repo", repo.host .. "/" .. repo.name,
        "--job", check.job, "--log-failed")
      options.stdout_tail = share
      options.timeout = remaining .. "s"
      local ok, result = pcall(k.exec, options)
      local logs = ok and result.code == 0 and result.stdout or "GitHub Actions logs unavailable."
      if logs ~= "" and #logs <= share then output = output .. header .. logs end
    end
  end
  return output
end

local function probe(input)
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
  if #failed == 0 then return {port = "pass", summary = "No failures among non-ignored checks"} end
  local summary = string.format("%d of %d checks failed", #failed, total)
  return {port = "fail", summary = summary, output = failure_output(input, repo, failed, output_limit - #summary - 1)}
end

local function doctor(plugin)
  local ok, version = pcall(run, plugin, nil, "--version")
  if not ok or version.code ~= 0 then
    local detail = ok and command_error("gh --version", version) or tostring(version)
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

return k.plugin {
  name = "github",
  version = "1",
  settings = {{name = "gh", type = "string", default = "gh", doc = "Path to the GitHub CLI"}},
  waits = {{
    mode = "checks",
    doc = "Wait for GitHub checks on the worktree HEAD at entry. Push that commit to the target repository before entering this wait.",
    ports = {"pass", "fail"},
    needs = {"worktree", "commit"},
    default_poll = "2m",
    min_poll = "30s",
    settings = {
      {name = "repo", type = "string",
        doc = "GitHub repository in [HOST/]OWNER/REPO format. If unset, gh repo view selects a repository from the worktree. Kontora caches the result for this wait. Set repo if you push elsewhere."},
      {name = "ignore", type = "string_list", doc = "Exclude check run names and commit status contexts by exact, case-sensitive match."},
      {name = "no_checks", type = "string", enum = {"wait", "pass", "fail"}, default = "wait",
        doc = "What to do when GitHub reports no checks, including for an unknown commit. If GitHub reports checks and all are ignored, the wait passes."},
    },
    probe = probe,
  }},
  doctor = doctor,
}
