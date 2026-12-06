package remote

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/web"
)

func TestAssistantRemotePolicy(t *testing.T) {
	for _, base := range []string{"http://127.0.0.1:8080", "http://[::1]:8080", "http://192.0.2.10:8080"} {
		t.Run(base, func(t *testing.T) {
			c, err := NewAssistant(base, "fixture-token")
			require.NoError(t, err)
			assert.Equal(t, base, c.Base())
			for _, hc := range []*http.Client{c.hc, c.assistantGateHTTP} {
				require.NotNil(t, hc.CheckRedirect)
				assert.Error(t, hc.CheckRedirect(&http.Request{}, nil))
				assert.Nil(t, hc.Transport.(*http.Transport).Proxy)
			}
			assert.Positive(t, c.hc.Transport.(*http.Transport).ResponseHeaderTimeout)
			assert.Zero(t, c.assistantGateHTTP.Transport.(*http.Transport).ResponseHeaderTimeout)
		})
	}
	for _, base := range []string{"", "http://localhost:8080", "http://127.0.0.1", "http://0.0.0.0:8080"} {
		_, err := NewAssistant(base, "")
		assert.Error(t, err, "not a concrete listener: %q", base)
	}

	ordinary := New("https://daemon.example", "fixture-token")
	assert.NotNil(t, ordinary.hc.Transport.(*http.Transport).Proxy)
	assert.Nil(t, ordinary.hc.CheckRedirect)
	_, err := ordinary.AssistantGateAsk(web.AssistantGateAskRequest{})
	assert.ErrorContains(t, err, "require an Assistant connection")
}

func TestAssistantRemoteDirectDaemon(t *testing.T) {
	const auth = "Bearer fixture-token"
	ask := web.AssistantGateAskRequest{Thread: "fixture-thread", Nonce: "fixture-turn", Tool: "Read"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tickets", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, auth, r.Header.Get("Authorization"))
		encodeList(w, []web.TicketInfo{{ID: "fixture-ticket"}})
	})
	mux.HandleFunc("POST /api/assistant/gate/ask", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, auth, r.Header.Get("Authorization"))
		var got web.AssistantGateAskRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		assert.Equal(t, ask, got)
		_ = json.NewEncoder(w).Encode(web.AssistantGateAskResponse{Allow: true})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c, err := NewAssistant(srv.URL, "fixture-token")
	require.NoError(t, err)
	tickets, _, err := c.ListTickets()
	require.NoError(t, err)
	require.Len(t, tickets, 1)
	assert.Equal(t, "fixture-ticket", tickets[0].ID)
	answer, err := c.AssistantGateAsk(ask)
	require.NoError(t, err)
	assert.True(t, answer.Allow)
}
