package remote

import (
	"net/http"
	"strings"
)

type mutationTransport struct {
	base  http.RoundTripper
	guard func(func() error) error
}

// GuardMutations applies a local board guard without changing remote-only clients.
func (c *Client) GuardMutations(guard func(func() error) error) *Client {
	wrap := func(hc *http.Client) {
		base := hc.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		hc.Transport = mutationTransport{base: base, guard: guard}
	}
	wrap(c.hc)
	if c.pluginCommandHTTP != c.hc {
		wrap(c.pluginCommandHTTP)
	}
	return c
}

func (t mutationTransport) Unwrap() http.RoundTripper { return t.base }

func (t mutationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	lookup := req.Method == http.MethodPost && (req.URL.Path == "/api/tickets/lookup" || req.URL.Path == "/api/tickets/query-fields")
	ticketWrite := strings.HasPrefix(req.URL.Path, "/api/tickets") && req.Method != http.MethodGet && !lookup
	creation := req.Method == http.MethodPost && (req.URL.Path == "/api/templates/create" || req.URL.Path == "/api/templates/create/with-fields")
	pluginWrite := req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/api/plugins/jobs/")
	switch req.URL.Path {
	case "/api/plugins/run", "/api/plugins/redeliver", "/api/plugins/resolve-delivery":
		pluginWrite = req.Method == http.MethodPost
	}
	if !ticketWrite && !creation && !pluginWrite {
		return t.base.RoundTrip(req)
	}
	var response *http.Response
	err := t.guard(func() error {
		var err error
		response, err = t.base.RoundTrip(req) //nolint:bodyclose // The caller owns the returned response body.
		return err
	})
	return response, err
}
