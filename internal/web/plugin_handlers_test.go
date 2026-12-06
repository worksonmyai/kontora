package web

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/registry"
)

type pluginMockService struct{ mockService }

func (*pluginMockService) ListPlugins() []registry.Status {
	return []registry.Status{{Name: "my ci", Path: "/plugins/my-ci.lua", State: "error", LastError: "/plugins/my-ci.lua:12: syntax error", Calls: 8, Errors: 2, Timeouts: 1, StateResets: 1, WaitModes: []string{"my ci/build"}, Actions: []string{"my ci/report"}, Events: []string{"status_changed"}, EventsDropped: 3}, {Name: "slack", Bundled: true, State: "loaded", ChannelTypes: []string{"slack/post"}}}
}

func (*pluginMockService) ReloadPlugin(_ context.Context, name string) error {
	if name != "my ci" {
		return ErrPluginNotFound
	}
	return nil
}

func TestPluginHandlers(t *testing.T) {
	srv := startHandlerTestServer(t, &pluginMockService{})
	for _, tc := range []struct {
		method, path string
		status       int
		body         string
	}{
		{"GET", "/api/plugins", 200, `[
			{"name":"my ci","path":"/plugins/my-ci.lua","bundled":false,"status":"error","last_error":"/plugins/my-ci.lua:12: syntax error","calls":8,"errors":2,"timeouts":1,"state_resets":1,"wait_modes":["my ci/build"],"actions":["my ci/report"],"events":["status_changed"],"events_dropped":3},
			{"name":"slack","bundled":true,"status":"loaded","calls":0,"errors":0,"timeouts":0,"state_resets":0,"channel_types":["slack/post"],"events_dropped":0}]`},
		{"POST", "/api/plugins/my%20ci/reload", 204, ""},
		{"POST", "/api/plugins/unknown/reload", 404, `{"error":"plugin not found"}`},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, "http://"+srv.Addr()+tc.path, nil)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, tc.status, resp.StatusCode)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			if tc.body == "" {
				require.Empty(t, body)
			} else {
				require.JSONEq(t, tc.body, string(body))
			}
		})
	}
}
