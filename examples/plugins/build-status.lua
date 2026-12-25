local k = require("kontora")

local function probe(input)
  local job = input.settings.job
  if not job or not job:match("^[%w_-]+$") then
    error(k.permanent("job must contain only letters, digits, underscores or hyphens"))
  end
  if not input.commit or not input.commit:match("^%x+$") then
    error(k.permanent("expected a hexadecimal commit ID"))
  end

  local base = input.plugin.settings.api_url
  if type(base) ~= "string" or not base:match("^https?://[^/]+") or base:find("[%s?#]") then
    error(k.permanent("api_url must be an absolute HTTP or HTTPS URL without a query or fragment"))
  end

  local url = base:gsub("/+$", "") .. "/builds/" .. job .. "/" .. input.commit
  local response = k.http.request { url = url, timeout = "5s" }
  if response.status == 429 then
    local seconds = response.headers["Retry-After"]
    if seconds and seconds:match("^%d+$") then
      error(k.retry_after(seconds .. "s", "Build API rate limited the request"))
    end
  end
  if response.status ~= 200 then error("Build API returned HTTP " .. response.status) end
  if response.body_error then error(response.body_error) end

  local build = k.json.decode(response.body)
  if type(build) ~= "table" then error("Expected a build object") end
  if build.state == "running" then return { summary = "Build is running" } end
  if build.state == "passed" then return { port = "pass", summary = "Build passed" } end
  if build.state == "failed" then
    local output = type(build.detail) == "string" and build.detail or nil
    return { port = "fail", summary = "Build failed", output = output }
  end
  error("Build API returned an unknown state")
end

return k.plugin {
  name = "build-status",
  version = "1",
  settings = {
    { name = "api_url", type = "string", required = true, doc = "Absolute HTTP or HTTPS base URL without a query or fragment" },
  },
  waits = {
    {
      mode = "build",
      doc = "Read the build result for the frozen commit",
      ports = { "pass", "fail" },
      needs = { "commit" },
      default_poll = "1m",
      min_poll = "15s",
      settings = {
        { name = "job", type = "string", required = true, doc = "Use only letters, digits, underscores, and hyphens" },
      },
      probe = probe,
    },
  },
}
