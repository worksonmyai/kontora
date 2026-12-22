local k = require("kontora")

-- An outcome with a line that starts with "Blocked:" needs a reply in Kontora.
local function blocked(outcome)
  return ("\n" .. outcome):find("\n%s*[Bb]locked:") ~= nil
end

return k.plugin {
  name = "telegram-review", version = "1.0.0", api_version = 2,
  required_features = { "telegram_handlers" },
  telegram_handlers = {{
    id = "outcome",
    render = function(input)
      if blocked(input.outcome) then
        return k.telegram.review { heading = "Blocked: open Kontora to reply" }
      end
      return k.telegram.review { heading = "Ready for review", done = input.can_complete }
    end,
    on_click = function(input)
      if blocked(input.outcome) then return nil end
      return k.telegram.complete_review()
    end,
  }},
}
