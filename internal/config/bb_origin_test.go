package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateBBOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, origin, token string
		wantError           string
	}{
		{name: "disabled with token", token: "token"},
		{name: "IPv4", origin: "http://127.0.0.1:38886"},
		{name: "IPv6", origin: "http://[::1]:38886"},
		{name: "hostname", origin: "https://localhost:443"},
		{name: "token", origin: "http://127.0.0.1:38886", token: "token", wantError: "web.token"},
		{name: "non-loopback", origin: "http://192.168.1.1:38886", wantError: "loopback"},
		{name: "wildcard", origin: "http://*:38886", wantError: "loopback"},
		{name: "missing port", origin: "https://localhost", wantError: "explicit port"},
		{name: "port out of range", origin: "http://localhost:65536", wantError: "explicit port"},
		{name: "zero port", origin: "http://localhost:0", wantError: "explicit port"},
		{name: "wrong scheme", origin: "ws://localhost:38886", wantError: "HTTP or HTTPS"},
		{name: "path", origin: "http://localhost:38886/", wantError: "no path"},
		{name: "query", origin: "http://localhost:38886?", wantError: "no path"},
		{name: "fragment", origin: "http://localhost:38886#", wantError: "no path"},
		{name: "credentials", origin: "http://user@localhost:38886", wantError: "web.bb_origin"},
		{name: "CSP separator", origin: "http://localhost:38886;https://example.test", wantError: "web.bb_origin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBBOrigin(tc.origin, tc.token)
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
		})
	}
}
