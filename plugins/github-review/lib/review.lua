local k = require("kontora")
local github = require("github")
local review = {}

local function valid(ref)
  if not ref or type(ref.repository) ~= "string" then return false end
  local owner, repo = ref.repository:match("^([%w-]+)/([%w_.-]+)$")
  if not owner or #owner > 39 or owner:match("^-") or owner:match("-$")
      or #repo > 100 or repo == "." or repo == ".." then return false end
  local n = ref.review_id
  return type(n) == "string" and n:match("^[1-9]%d*$")
    and (#n < 19 or (#n == 19 and n <= "9223372036854775807"))
end

local function permitted(report)
  local ok, projects = pcall(k.projects.list, {})
  if not ok then return false end
  for _, project in ipairs(projects) do
    if project.name == report.project then
      return project.review_evidence == true and project.resolved_path == report.project_path
        and type(project.github_repo) == "string"
        and project.github_repo:lower() == report.external.repository:lower()
    end
  end
  return false
end

-- Only keep the latest head per association. The view cannot read config;
-- host revisions partition snapshots across mapping and provider changes.
local function scope(ticket, report)
  return k.json.encode({ ticket, report.project, report.project_revision or "", report.provider_revision or "", report.id,
    report.external.repository, report.external.review_id, report.head or "" })
end

local lifetime = 120
local function fresh(row)
  local age = os.time() - row.at
  return age >= 0 and age < lifetime
end

local function publish(cache, key, row)
  row.at = os.time()
  cache[key] = row
  local count, oldest = 0, nil
  for id, item in pairs(cache) do
    count = count + 1
    if id ~= key and (not oldest or item.at < cache[oldest].at) then oldest = id end
  end
  if count > 64 then cache[oldest] = nil end
  k.state.set("reviews", cache)
end

function review.refresh(input)
  local report = input.review
  if not report or not valid(report.external) then return { status = "unavailable" } end
  local key = scope(input.ticket_id, report)
  local cache = k.state.get("reviews") or {}
  local function authorized() return permitted(report) end
  if not authorized() then return { status = "unavailable" } end
  -- Commands on one instance are serialized. A queued refresh shares the
  -- preceding result, but never extends its lifetime or reuses a moving head.
  local row = cache[key]
  if row and fresh(row) and row.status ~= "unavailable" and row.status ~= "stale" then
    return { status = row.status }
  end
  local retry_key = "retry_at:" .. (report.provider_revision or "")
  if os.time() < (k.state.get(retry_key) or 0) then
    row = { status = "unavailable" }
  else
    row = github.fetch(report.external, authorized, retry_key)
    if not authorized() then return { status = "unavailable" } end
  end
  publish(cache, key, row)
  return { status = row.status }
end

function review.render(input)
  local ticket = input.tickets[1]
  local report = ticket.review
  local components, expires_at = {}, nil
  local function text(value) table.insert(components, { type = "text", text = value }) end
  if not report or not valid(report.external) then
    text("Checks unavailable: no valid pull request")
    return { components = components }
  end
  local row = (k.state.get("reviews") or {})[scope(ticket.id, report)]
  if not row then
    text("Not fetched")
  else
    local status = fresh(row) and row.status or "stale"
    if status ~= "stale" then expires_at = row.at + lifetime end
    text("Checks: " .. status)
    if row.counts and status ~= "stale" then
      text(string.format("%d passed, %d pending, %d failed", row.counts.passed, row.counts.pending, row.counts.failed))
    end
    text(os.date("!Fetched %Y-%m-%d %H:%M:%S UTC", row.at))
    if row.head then
      text("PR head: " .. row.head)
      if row.checked then text("Checked earlier head: " .. row.checked) end
      text("Report HEAD: " .. (report.head or "unknown"))
      if report.head and report.head:lower() ~= row.head then text("Mismatch: PR head differs from report HEAD") end
    end
  end
  table.insert(components, { type = "button", command = "refresh", label = "Refresh checks" })
  return { components = components, expires_at = expires_at }
end

return review
