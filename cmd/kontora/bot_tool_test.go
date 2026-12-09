package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBotToolPrintsRequestIDForRetry(t *testing.T) {
	const args = `{ "id": "kon-test" }`
	calls := make(chan web.BotToolRequest, 2)
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/api/bot-tool", r.URL.Path)
		var req web.BotToolRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		calls <- req
		if count.Add(1) == 1 {
			http.Error(w, `{"error":"Response unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	env := []string{"KONTORA_BOT_URL=" + srv.URL, "KONTORA_BOT_TOKEN=kbot_fixture"}
	out, diagnostics, err := runCLISeparated(t, env, nil, "bot-tool", "ticket.queue", args)
	require.Error(t, err)
	require.Empty(t, out)
	line, _, _ := strings.Cut(diagnostics, "\n")
	id, ok := strings.CutPrefix(line, "Bot tool request ID: ")
	require.True(t, ok, diagnostics)
	require.NotEmpty(t, id)
	require.Len(t, calls, 1)
	require.Equal(t, web.BotToolRequest{Name: "ticket.queue", RequestID: id, Arguments: args}, <-calls)

	out, diagnostics, err = runCLISeparated(t, env, nil, "bot-tool", "--request-id", id, "ticket.queue", args)
	require.NoError(t, err, diagnostics)
	require.JSONEq(t, `{"ok":true}`, out)
	require.Len(t, calls, 1)
	require.Equal(t, web.BotToolRequest{Name: "ticket.queue", RequestID: id, Arguments: args}, <-calls)
}
