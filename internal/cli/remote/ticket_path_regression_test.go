package remote

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBugHuntC4TicketIDRoundTripsAsOneSegment(t *testing.T) {
	const id = "édition 100%"
	for _, tc := range []struct {
		method, suffix string
		call           func(*Client) error
	}{
		{http.MethodGet, "", func(c *Client) error { _, err := c.GetTicket(id); return err }},
		{http.MethodDelete, "", func(c *Client) error { return c.DeleteTicket(id) }},
		{http.MethodPost, "/pause", func(c *Client) error { return c.Pause(id) }},
		{http.MethodPost, "/move", func(c *Client) error { return c.Move(id, "open") }},
		{http.MethodPost, "/note", func(c *Client) error { return c.Note(id, "Checked", "", "") }},
	} {
		t.Run(tc.method+tc.suffix, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc(tc.method+" /api/tickets/{id}"+tc.suffix, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, id, r.PathValue("id"))
				assert.Equal(t, "/api/tickets/%C3%A9dition%20100%25"+tc.suffix, r.URL.EscapedPath())
				_, _ = w.Write([]byte(`{}`))
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			require.NoError(t, tc.call(New(srv.URL, "")))
		})
	}
}

func TestBugHuntC4MissingTicketIDRefused(t *testing.T) {
	_, err := escapeTicketID("")
	require.ErrorContains(t, err, "invalid ticket ID")
}
