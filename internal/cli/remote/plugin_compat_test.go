package remote_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
)

func TestPluginRunLegacyBoardRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/catalog":
			assert.Equal(t, "jobs", r.Header.Get("X-Kontora-Plugin-Features"))
			_, _ = io.WriteString(w, `{"board":"b","revision":"current","commands":[{"id":"ci/check","scope":"board"}]}`)
		case "/api/plugins/run":
			var body map[string]json.RawMessage
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.NotContains(t, body, "features", "strict legacy daemons reject unknown fields, even null")
			_, _ = io.WriteString(w, `{"request_id":"R-1","status":"complete"}`)
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
	}))
	defer srv.Close()
	client := remote.New(srv.URL, "test")
	for _, tc := range []struct{ command, revision string }{{"ci/check", "current"}, {"ci/removed", "old"}} {
		opts := cli.PluginRunOptions{RequestID: "R-1", Revision: tc.revision}
		require.NoError(t, cli.RunPlugin(client, tc.command, opts, io.Discard, io.Discard))
	}
}
