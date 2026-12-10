package remote

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/web"
)

func TestTicketLookupReadDoesNotBypassWriteGuardForNamesake(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/api/tickets/lookup" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"tickets":[],"total":0}`)
	}))
	defer srv.Close()
	refused := errors.New("test write guard refused")
	client := New(srv.URL, "").GuardMutations(func(func() error) error { return refused })
	_, err := client.LookupTicketMetadata(web.TicketLookupRequest{Mode: web.TicketLookupSearch, Scope: web.TicketLookupPrimary, Limit: 1})
	require.NoError(t, err)
	err = client.UpdateTicket("lookup", web.UpdateTicketRequest{Body: new("# A write")})
	require.ErrorIs(t, err, refused)
	require.EqualValues(t, 1, requests.Load())
}
