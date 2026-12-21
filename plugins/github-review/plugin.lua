local k = require("kontora")
local review = require("review")

-- Bind github to https://api.github.com with methods: [GET], no credential.
return k.plugin {
  name = "github-review", version = "1.0.0", api_version = 2,
  required_features = { "commands", "views", "view_controls", "review_report", "providers" },
  permissions = { "tickets.read", "config.read", "state.read", "state.write", "provider.http:github" },
  commands = {{
    id = "refresh", label = "Refresh checks", scope = "ticket", timeout = "15s",
    effects = { "state.write" },
    result = {{ name = "status", type = "string", required = true }},
    run = review.refresh,
  }},
  views = {{
    id = "checks", kind = "workflow_evidence", label = "GitHub checks",
    features = { "view_controls", "review_report" }, commands = { "refresh" },
    render = review.render,
  }},
}
