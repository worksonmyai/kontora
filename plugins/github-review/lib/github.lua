local k = require("kontora")
local checks = require("checks")
local github = {}

-- Anonymous quota is shared across reports. Honor exhaustion even on the
-- last successful response, before attempting another page or head check.
local function throttle(status, headers, retry_key)
  local exhausted = headers["x-ratelimit-remaining"] == "0"
  local delay = tonumber(headers["retry-after"])
  if status ~= 429 and status ~= 403 and not exhausted and not delay then return end
  local now = os.time()
  -- Secondary limits can include a distant reset for a still-usable primary quota.
  local reset = exhausted and tonumber(headers["x-ratelimit-reset"]) or 0
  local retry = math.max(now + (delay or 0), reset)
  if retry <= now or retry > now + 86400 then retry = now + 60 end
  k.state.set(retry_key, retry)
end

-- A single page per endpoint; never follow provider-supplied URLs. Reject
-- oversized bodies before decoding (well below the host's truncation limit).
local function get(path, retry_key)
  local ok, response = pcall(k.http.request, {
    provider = "github", method = "GET", path = path, timeout = "3s",
  })
  if not ok then return nil, "unavailable" end
  local headers = {}
  for name, value in pairs(response.headers or {}) do headers[name:lower()] = value end
  throttle(response.status, headers, retry_key)
  if response.status == 206 then return nil, "incomplete" end
  if response.status ~= 200 then return nil, "unavailable" end
  local more = headers.link and headers.link:lower():find('rel%s*=%s*"?next')
  if more or response.body_error or #response.body > 2 * 1024 * 1024 then return nil, "incomplete" end
  local decoded, data = pcall(k.json.decode, response.body)
  if not decoded or type(data) ~= "table" then return nil, "incomplete" end
  return data
end

local function pull_head(data, ref)
  if not data or type(data.head) ~= "table" then return end
  if data.number ~= nil and tostring(data.number) ~= ref.review_id then return end
  if data.base ~= nil then
    local repo = type(data.base) == "table" and data.base.repo
    if type(repo) ~= "table" or type(repo.full_name) ~= "string"
        or repo.full_name:lower() ~= ref.repository:lower() then return end
  end
  local sha = data.head.sha
  if type(sha) == "string" and #sha == 40 and sha:match("^%x+$") then return sha:lower() end
end

function github.fetch(ref, authorized, retry_key)
  local root = "/repos/" .. ref.repository
  local pull = root .. "/pulls/" .. ref.review_id
  -- The caller verified the first request before looking up the cache.
  local function next_get(path)
    if not authorized() or os.time() < (k.state.get(retry_key) or 0) then return nil, "unavailable" end
    return get(path, retry_key)
  end
  local first, first_err = get(pull, retry_key)
  local head = pull_head(first, ref)
  if not head then return { status = first_err or "unavailable" } end
  local commit = root .. "/commits/" .. head
  local runs, run_err = next_get(commit .. "/check-runs?per_page=100&page=1")
  if not runs then return { status = run_err, head = head } end
  local statuses, status_err = next_get(commit .. "/statuses?per_page=100&page=1")
  if not statuses then return { status = status_err, head = head } end
  local result, counts = checks.aggregate(head, runs, statuses)
  local data, err = next_get(pull)
  local current = pull_head(data, ref)
  if not current then return { status = err or "unavailable", head = head } end
  if current ~= head then return { status = "stale", head = current, checked = head } end
  -- GitHub may omit check runs for a fork, even when commit statuses exist.
  local source = data.head.repo
  if result ~= "incomplete" and #runs.check_runs == 0 and (type(source) ~= "table" or type(source.full_name) ~= "string"
      or source.full_name:lower() ~= ref.repository:lower()) then
    return { status = "incomplete", head = head }
  end
  return { status = result, head = head, counts = counts }
end

return github
