package registry

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestTelegramHandler(t *testing.T) {
	r := workerRegistry(t, `
local k = require('kontora')
return k.plugin{name='example',api_version=2,required_features={'telegram_handlers'},
 settings={{name='label',type='string'}},
 telegram_handlers={{id='outcome',
   render=function(i) assert(i.plugin==nil) return k.telegram.review{done=i.can_complete} end,
   on_click=function() return k.telegram.complete_review() end}}}`, lua.Options{})
	generation, ok := r.LookupTelegramHandler("ci/outcome")
	require.True(t, ok)
	render, click := pluginwire.TelegramRenderInput{Outcome: "ok", CanComplete: true}, pluginwire.TelegramClickInput{UserID: "5"}
	layout, err := r.RenderTelegramReview(t.Context(), "ci/outcome", generation, render)
	require.NoError(t, err)
	require.True(t, layout.Done)
	result, err := r.ClickTelegramReview(t.Context(), "ci/outcome", generation, click)
	require.NoError(t, err)
	require.True(t, result.Complete)

	for _, tc := range []struct{ name, generation string }{
		{"ci/outcome", ""}, {"ci/outcome", "earlier"}, {"ci/other", generation}, {"example/outcome", generation}, {"outcome", generation},
	} {
		_, err := r.RenderTelegramReview(t.Context(), tc.name, tc.generation, render)
		require.ErrorIs(t, err, ErrUnavailable)
		result, err := r.ClickTelegramReview(t.Context(), tc.name, tc.generation, click)
		require.ErrorIs(t, err, ErrUnavailable)
		require.False(t, result.Complete)
	}
	_, err = r.Invoke(t.Context(), pluginwire.TelegramClick, "ci/outcome", generation, nil)
	require.ErrorIs(t, err, ErrUnavailable, "only the Telegram methods may run a handler")
	require.NoError(t, r.Close(t.Context()))
	_, ok = r.LookupTelegramHandler("ci/outcome")
	require.False(t, ok)
	_, err = r.ClickTelegramReview(t.Context(), "ci/outcome", generation, click)
	require.ErrorIs(t, err, ErrUnavailable)
}
