package lua

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	telegramRenderInput = `{"ticket":{"id":"t1","title":"Add search"},"outcome":"Works","can_complete":true}`
	telegramClickInput  = `{"ticket":{"id":"t1","title":"Add search"},"outcome":"Works","user_id":"5"}`
)

func telegramPackage(render, click string) string {
	return fmt.Sprintf(`local k = require('kontora')
local get = k.credentials.get
return k.plugin{name='reviews',api_version=2,required_features={'telegram_handlers'},
  permissions={'state.read','credential:TOKEN','tickets.read','exec:*','http:https://ci.example.org'},
  telegram_handlers={{id='outcome',render=function(input) %s end,on_click=function(input) %s end}}}`, render, click)
}

func TestAPI2TelegramHandler(t *testing.T) {
	const complete = `return k.telegram.complete_review()`
	const review = `return k.telegram.review{done=true}`
	for _, tc := range []struct{ name, kind, body, want, wantErr string }{
		{name: "layout", body: `return k.telegram.review{heading=input.ticket.id .. ' ' .. input.outcome, done=input.can_complete}`, want: `{"heading":"t1 Works","done":true}`},
		{name: "read only", body: `return k.telegram.review{}`, want: `{"done":false}`},
		{name: "render declines", body: `return nil`, want: `{"done":false,"declined":true}`},
		{name: "layout with a ticket", body: `return k.telegram.review{done=true,ticket='t2'}`, wantErr: "unknown key"},
		{name: "layout with a label", body: `return k.telegram.review{done='Ship'}`, wantErr: "done"},
		{name: "heading over two lines", body: `return k.telegram.review{heading='a\nb'}`, wantErr: "one line"},
		{name: "plain table", body: `return {done=true}`, wantErr: "k.telegram.review"},
		{name: "completion while rendering", body: complete, wantErr: "only available"},
		{name: "render error", body: `error('broken')`, wantErr: "broken"},

		{name: "complete", kind: pluginwire.TelegramClick, body: `assert(input.user_id=='5') ` + complete, want: `{"complete":true}`},
		{name: "click declines", kind: pluginwire.TelegramClick, body: `return nil`, want: `{"complete":false}`},
		{name: "boolean", kind: pluginwire.TelegramClick, body: `return true`, wantErr: "k.telegram.complete_review"},
		{name: "another ticket", kind: pluginwire.TelegramClick, body: `return k.telegram.complete_review('t2')`, wantErr: "takes no arguments"},
		{name: "layout on click", kind: pluginwire.TelegramClick, body: review, wantErr: "only available"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, kind, input := telegramPackage(tc.body, complete), pluginwire.TelegramRender, telegramRenderInput
			if tc.kind != "" {
				source, kind, input = telegramPackage(review, tc.body), tc.kind, telegramClickInput
			}
			p, d, err := loadAPI2(t, source)
			require.NoError(t, err)
			require.Equal(t, []pluginwire.TelegramHandlerDescriptor{{ID: "outcome"}}, d.TelegramHandlers)
			out, err := p.Invoke(t.Context(), kind, "outcome", json.RawMessage(input))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, out)
				return
			}
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(out))
		})
	}
}

func TestAPI2TelegramHandlerDeniesHostCalls(t *testing.T) {
	const denied = `
  for _, call in ipairs{
    function() return get('TOKEN') end,
    function() return k.state.get('key') end,
    function() return k.tickets.get('t2') end,
    function() return k.http.request{url='https://ci.example.org'} end,
    function() return k.exec{'never'} end,
    function() k.log.info(input.outcome) end,
    function() print(input.outcome) end,
    function() return os.time() end,
  } do
    local ok, err = pcall(call)
    assert(not ok and tostring(err):find('denied'), tostring(err))
  end `
	p, _, err := loadAPI2(t, telegramPackage(denied+`return k.telegram.review{}`, denied+`return nil`))
	require.NoError(t, err)
	for kind, input := range map[string]string{pluginwire.TelegramRender: telegramRenderInput, pluginwire.TelegramClick: telegramClickInput} {
		_, err := p.Invoke(t.Context(), kind, "outcome", json.RawMessage(input))
		require.NoError(t, err)
		_, err = p.Invoke(t.Context(), kind, "outcome", json.RawMessage(`{"settings":{}}`))
		require.ErrorContains(t, err, "invalid Telegram handler input")
	}
}

func TestAPI2TelegramHandlerDeclarations(t *testing.T) {
	for _, tc := range []struct{ handler, want string }{
		{`{id='outcome',on_click=function() end}`, "render"},
		{`{id='outcome',render=function() end}`, "on_click"},
		{`{id='a/b',render=function() end,on_click=function() end}`, "invalid id"},
		{`{id='outcome',label='Ship',render=function() end,on_click=function() end}`, "unknown key"},
	} {
		_, _, err := loadAPI2(t, `return require('kontora').plugin{name='reviews',api_version=2,
  required_features={'telegram_handlers'},telegram_handlers={`+tc.handler+`}}`)
		require.ErrorIs(t, err, ErrInvalidDescriptor, tc.handler)
		require.ErrorContains(t, err, tc.want, tc.handler)
	}
}
