local k = require("kontora")

local permanent_errors = {
  account_inactive = true,
  cannot_reply_to_message = true,
  channel_not_found = true,
  invalid_auth = true,
  is_archived = true,
  missing_scope = true,
  no_permission = true,
  no_text = true,
  not_allowed_token_type = true,
  not_authed = true,
  not_in_channel = true,
  restricted_action_thread_locked = true,
  token_expired = true,
  token_revoked = true,
}

local escapes = { ["&"] = "&amp;", ["<"] = "&lt;", [">"] = "&gt;" }

local function rate_limited(response, message)
  local seconds = response.headers["Retry-After"]
  if seconds and seconds:match("^%d+$") then
    error(k.retry_after(seconds .. "s", message))
  end
  error(message)
end

local function post_message(url, token, message)
  local response = k.http.request {
    method = "POST",
    url = url,
    headers = { Authorization = "Bearer " .. token, ["Content-Type"] = "application/json" },
    body = k.json.encode(message),
  }
  if response.status == 429 then
    rate_limited(response, "Slack rate limited chat.postMessage")
  end
  if response.status < 200 or response.status >= 300 then
    local failure = "Slack chat.postMessage: HTTP " .. response.status
    if response.status >= 400 and response.status < 500 and response.status ~= 408 then
      error(k.permanent(failure))
    end
    error(failure)
  end

  -- Slack can return HTTP 200 for a failed post.
  local body = k.json.decode(response.body)
  if type(body) ~= "table" or type(body.ok) ~= "boolean" then
    error("Slack chat.postMessage: missing boolean ok")
  end
  if body.ok then return body end

  local code = body.error
  if type(code) ~= "string" or code == "" then
    error("Slack chat.postMessage: ok=false without a string error code")
  end
  local failure = "Slack chat.postMessage: " .. code
  if code == "ratelimited" or code == "rate_limited" then
    rate_limited(response, failure)
  end
  if permanent_errors[code] then error(k.permanent(failure)) end
  error(failure)
end

local thread_lifetime = 30 * 24 * 60 * 60

local function active_threads(threads, now)
  if type(threads) ~= "table" then return {}, threads ~= nil end
  local active, dirty = {}, false
  for key, thread in pairs(threads) do
    if type(key) == "string" and type(thread) == "table"
      and type(thread.ts) == "string" and thread.ts ~= ""
      and type(thread.created_at) == "number" and now - thread.created_at <= thread_lifetime then
      active[key] = thread
    else
      dirty = true
    end
  end
  return active, dirty
end

local function save_threads(key, parent, now)
  k.state.update("threads", function(latest)
    local threads, dirty = active_threads(latest, now)
    if parent and not threads[key] then
      threads[key] = parent
      return threads
    end
    if dirty then return threads end
  end)
end

local function deliver(channel, event)
  local url = channel.plugin.settings.api_url:gsub("/+$", "") .. "/chat.postMessage"
  local message = {
    channel = channel.settings.channel,
    text = event.text:gsub("[&<>]", escapes),
  }
  if not channel.settings.thread then
    post_message(url, channel.secret, message)
    return
  end

  local threads, dirty = active_threads(k.state.get("threads"), os.time())
  local key = k.json.encode({ url, message.channel, event.ticket })
  local parent = threads[key]
  if parent then message.thread_ts = parent.ts end
  local body = post_message(url, channel.secret, message)
  local now = os.time()
  local new_parent
  if not parent then
    if type(body.ts) == "string" and body.ts ~= "" then
      new_parent = { ts = body.ts, created_at = now }
    else
      k.log.warn("Slack chat.postMessage returned ok=true without a non-empty string in ts for the parent message", {
        channel = message.channel, ticket = event.ticket,
      })
    end
  end
  if new_parent or dirty then
    -- Slack accepted the post. Retrying it cannot repair a local write failure.
    local saved, err = pcall(save_threads, key, new_parent, now)
    if not saved then
      k.log.warn("Slack accepted the post, but Kontora could not save thread state", {
        channel = message.channel, ticket = event.ticket, error = tostring(err),
      })
    end
  end
end

return k.plugin {
  name = "slack",
  version = "1",
  settings = {
    { name = "api_url", type = "string", default = "https://slack.com/api", doc = "Base URL including any API path prefix. The plugin appends `/chat.postMessage`." },
  },
  channels = {
    {
      type = "message",
      secret = true,
      settings = {
        { name = "channel", type = "string", required = true, doc = "Slack channel ID" },
        { name = "thread", type = "bool", default = true, doc = "Use one thread per ticket per Slack channel. Start a new thread when the parent is more than 30 days old." },
      },
      deliver = deliver,
    },
  },
}
