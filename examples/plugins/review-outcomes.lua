local k = require("kontora")

return k.plugin {
  name = "review-outcomes",
  version = "1",
  web_views = {
    { id = "review", kind = "human_review_queue", label = "Review outcomes" },
  },
}
