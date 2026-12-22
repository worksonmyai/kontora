package httpsend

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

type wrapper struct{ http.RoundTripper }

type transparent struct{ wrapper }

func (t transparent) Unwrap() http.RoundTripper { return t.RoundTripper }

func TestDo(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	server := func(handler http.HandlerFunc) string {
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	ok := server(func(http.ResponseWriter, *http.Request) {})
	dropped := server(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	redirected := server(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, closed.URL, http.StatusTemporaryRedirect)
	})
	standard := http.DefaultTransport
	for _, tc := range []struct {
		name, url string
		transport http.RoundTripper
		sent, err bool
	}{
		{"reply", ok, standard, true, false},
		{"refused", closed.URL, standard, false, true},
		{"default transport", closed.URL, nil, false, true},
		{"lost reply", dropped, standard, true, true},
		{"refused after a redirect", redirected, standard, true, true},
		{"unsupported scheme", "invalid://server", standard, false, true},
		{"unknown transport", closed.URL, wrapper{standard}, true, true},
		{"unwrapped transport", closed.URL, transparent{wrapper{standard}}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, tc.url, nil)
			require.NoError(t, err)
			resp, sent, err := Do(&http.Client{Transport: tc.transport}, req)
			if resp != nil {
				resp.Body.Close()
			}
			require.Equal(t, tc.err, err != nil, err)
			require.Equal(t, tc.sent, sent)
		})
	}
}
