package worker

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const telegramScript = `
return k.plugin{name='reviews',api_version=2,required_features={'telegram_handlers'},
 telegram_handlers={{id='outcome',
   render=function(i)
     if i.outcome=='loop' then while true do end end
     return k.telegram.review{heading=i.ticket.title,done=i.can_complete}
   end,
   on_click=function(i) if i.user_id=='5' then return k.telegram.complete_review() end return nil end}}}`

func TestWorkerTelegramHandler(t *testing.T) {
	p, _, err := Load(t.Context(), source(telegramScript), lua.Options{}, nil)
	require.NoError(t, err)
	defer p.Close(t.Context())
	for _, tc := range []struct{ kind, input, want string }{
		{pluginwire.TelegramRender, `{"ticket":{"id":"t1","title":"Search"},"outcome":"ok","can_complete":true}`, `{"heading":"Search","done":true}`},
		{pluginwire.TelegramClick, `{"ticket":{"id":"t1","title":"Search"},"outcome":"ok","user_id":"5"}`, `{"complete":true}`},
		{pluginwire.TelegramClick, `{"ticket":{"id":"t1","title":"Search"},"outcome":"ok","user_id":"6"}`, `{"complete":false}`},
	} {
		out, err := p.Invoke(t.Context(), tc.kind, "outcome", json.RawMessage(tc.input))
		require.NoError(t, err)
		require.JSONEq(t, tc.want, string(out))
	}
	started := time.Now()
	_, err = p.Invoke(t.Context(), pluginwire.TelegramRender, "outcome", json.RawMessage(`{"ticket":{"id":"t1","title":"Search"},"outcome":"loop","can_complete":true}`))
	require.Error(t, err)
	require.Less(t, time.Since(started), 10*time.Second)
}

func TestWorkerTelegramFrames(t *testing.T) {
	var logs bytes.Buffer
	p := &Plugin{
		life: t.Context(), setup: []byte(`{}`), descriptor: json.RawMessage(`{}`),
		opts:    lua.Options{Logger: slog.New(slog.NewTextHandler(&logs, nil)), LookupEnv: func(string) string { t.Error("environment read"); return "" }},
		allowed: map[string]bool{"env:SECRET": true, "credential:SECRET": true, "tickets.read": true, "state.read": true},
	}
	for _, kind := range []string{pluginwire.TelegramRender, pluginwire.TelegramClick} {
		req := request{Method: "invoke", Kind: kind, ID: "outcome"}
		for op, data := range map[string]string{
			"log": `{"level":"INFO","msg":"leak"}`, "env": `"SECRET"`, "credential": `"SECRET"`,
			"tickets.get": `"other"`, "state": `{"Op":"get","Key":"live"}`, "exec": `{}`, "events.emit": `{}`,
		} {
			var child, parent bytes.Buffer
			require.NoError(t, send(&child, response(struct{}{}, nil)))
			require.NoError(t, send(&child, message{Type: "entered"}))
			require.NoError(t, send(&child, message{Type: "host", Op: op, Data: json.RawMessage(data)}))
			timer := time.NewTimer(time.Minute)
			_, err := p.exchange(t.Context(), req, &parent, &child, timer, time.Now())
			timer.Stop()
			require.ErrorIs(t, err, errDenied, op)
		}
		for _, data := range []string{`{"ticket":"t2"}`, `[]`, `{"done":true,"declined":true}`, `{"complete":"yes"}`} {
			_, err := message{Type: "result", Data: json.RawMessage(data)}.callbackResult(req, true, false)
			require.Error(t, err, data)
		}
	}
	require.Empty(t, logs.String())
}
