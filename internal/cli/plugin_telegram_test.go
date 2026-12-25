package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

const telegramPackage = `
return k.plugin{name='reviews',api_version=2,required_features={'telegram_handlers'},
  permissions={'state.read','credential:TOKEN'},
  telegram_handlers={{id='outcome',
    render=function(input)
      if input.outcome=='secret' then return k.telegram.review{heading=k.credentials.get('TOKEN')} end
      if input.outcome=='table' then return {done=true} end
      return nil
    end,
    on_click=function(input)
      if input.outcome=='state' then k.state.get('live') end
      return k.telegram.complete_review()
    end}}}`

func TestPluginSequenceTelegram(t *testing.T) {
	const ticket = `"ticket":{"id":"t1","title":"Search"}`
	out, err := runPackageFixture(t, telegramPackage, `{"version":2,"env":{"TOKEN":"private"},"state":{"live":"private"},
  "grants":["state.read","credential:TOKEN"],"steps":[
    {"method":"telegram_render","input":{`+ticket+`,"outcome":"ok","can_complete":true},"result":{"declined":true,"done":false}},
    {"method":"telegram_render","input":{`+ticket+`,"outcome":"table","can_complete":true},"error":{"contains":"k.telegram.review"}},
    {"method":"telegram_render","input":{`+ticket+`,"outcome":"secret","can_complete":true},"error":{"contains":"denied"}},
    {"method":"telegram_click","input":{`+ticket+`,"outcome":"state","user_id":"5"},"error":{"contains":"denied"}},
    {"method":"telegram_click","input":{`+ticket+`,"outcome":"ok","user_id":"5"},"result":{"complete":true}}]}`)
	require.NoError(t, err)
	require.Equal(t, "OK: reviews (5 steps)\n", out)
	_, err = runPackageFixture(t, telegramPackage, `{"version":2,"steps":[{"method":"telegram_click","input":{"revision":"abc"}}]}`)
	require.ErrorContains(t, err, "unknown")
}

func TestPluginTelegramReviewPackage(t *testing.T) {
	const path = "../../plugins/telegram-review"
	var out bytes.Buffer
	require.NoError(t, TestPluginDir(t.Context(), &out, path))
	require.Equal(t, "tests/blocked.json: OK: telegram-review (2 steps)\ntests/ready.json: OK: telegram-review (2 steps)\n", out.String())
	out.Reset()
	require.NoError(t, LintPlugin(t.Context(), &out, path))

	cfg := &config.Config{Notifications: config.Notifications{Channels: map[string]config.NotifyChannel{
		"personal": {Type: config.NotifyTelegram, Review: &config.TelegramReview{Handler: "reviews/outcome"}},
	}}}
	require.Equal(t, []string{"notifications.channels.personal.review.handler: reviews/outcome"}, pluginConsumers(cfg, "reviews"))
}
