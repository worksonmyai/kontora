package web

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

const botTransportTestToken = BotTokenPrefix + "test-capability"

type botToolStub struct {
	mockService
	calls []BotToolRequest
}

func (*botToolStub) CheckBotToken(token string) bool { return token == botTransportTestToken }
func (*botToolStub) BotToolHelp() string             { return `ticket.get {"id":"kon-test"}` }

func (s *botToolStub) UseBotTool(_ context.Context, _ string, req BotToolRequest) (any, error) {
	s.calls = append(s.calls, req)
	return map[string]string{"title": "Review the report"}, nil
}

func TestBotToolTransport(t *testing.T) {
	call := `{"name":"ticket.get","request_id":"read-1","arguments":"{\"id\":\"kon-test\"}"}`
	for _, tc := range []struct {
		name, path, token, body, result string
		status, calls                   int
	}{
		{"scoped tool", "/api/bot-tool", botTransportTestToken, call, `"title":"Review the report"`, http.StatusOK, 1},
		{"shared token is not a bot", "/api/bot-tool", "operator-token", call, "credential expired or invalid", http.StatusUnauthorized, 0},
		{"no raw config", "/api/config/raw", botTransportTestToken, `{}`, "only authorizes bot tools", http.StatusForbidden, 0},
		{"MCP handshake", "/api/bot-mcp", botTransportTestToken, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`, `"protocolVersion":"2025-03-26"`, http.StatusOK, 0},
		{"MCP discovery", "/api/bot-mcp", botTransportTestToken, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, `"name":"kontora_action"`, http.StatusOK, 0},
		{"MCP invocation", "/api/bot-mcp", botTransportTestToken, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kontora_action","arguments":` + call + `}}`, `"isError":false`, http.StatusOK, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &botToolStub{}
			w := automationRequest(automationTestServer(t, svc, "operator-token"), "POST", tc.path, tc.body, map[string]string{"Authorization": "Bearer " + tc.token})
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), tc.result)
			require.Len(t, svc.calls, tc.calls)
			if tc.calls != 0 {
				require.Equal(t, BotToolRequest{Name: "ticket.get", RequestID: "read-1", Arguments: `{"id":"kon-test"}`}, svc.calls[0])
			}
		})
	}

	for _, tc := range []struct {
		name, board, presented, method, path string
		status                               int
	}{
		{"prefixed board token", "kbot_operator", "kbot_operator", "GET", "/api/bots", http.StatusOK},
		{"bot cannot use board API", "kbot_operator", botTransportTestToken, "GET", "/api/bots", http.StatusForbidden},
		{"bot cannot use open board API", "", botTransportTestToken, "GET", "/api/bots", http.StatusForbidden},
		{"configured token never treated as bot", botTransportTestToken, botTransportTestToken, "POST", "/api/bot-tool", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &botToolStub{}
			w := automationRequest(automationTestServer(t, svc, tc.board), tc.method, tc.path, call, map[string]string{"Authorization": "Bearer " + tc.presented})
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Empty(t, svc.calls)
		})
	}
}
