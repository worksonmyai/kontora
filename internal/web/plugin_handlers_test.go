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
	return []registry.Status{
		{
			Name: "my ci", Path: "/plugins/my-ci.lua", FailedPath: "/plugins/draft.lua", State: "error", LastError: "/plugins/draft.lua:12: syntax error",
			Calls: 8, Errors: 2, Timeouts: 1, StateResets: 1, WaitModes: []string{"my ci/build"}, Actions: []string{"my ci/report"}, Events: []string{"status_changed"}, EventsDropped: 3,
			Subscriptions: []registry.SubscriptionStatus{
				{ID: "my ci/observe", Event: "note_added"},
				{ID: "my ci/save", Event: "ticket_created", Durable: true},
			},
			ActiveRuntime: &registry.RuntimeIdentity{
				InstallID: "runtime1", Name: "ci", Version: "1", APIVersion: 2,
				SourceSHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			},
			ReloadError:      &registry.ReloadError{Message: "/plugins/draft.lua:12: syntax error", Scope: "plugin"},
			CallbackFailures: 1, LastRegistryQueueDelayMS: new(1.25), LastEventQueueDelayMS: new(0.0),
		},
		{
			Name: "slack", Bundled: true, State: "loaded", ChannelTypes: []string{"slack/post"},
			ActiveRuntime: &registry.RuntimeIdentity{
				InstallID: "runtime2", Name: "slack", Version: "1",
				SourceSHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			},
		},
		{
			Name: "new", Path: "/plugins/new.lua", State: "error", LastError: "missing file",
			ReloadError: &registry.ReloadError{Message: "missing file", Scope: "plugin"},
		},
	}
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
			{"name":"my ci","path":"/plugins/my-ci.lua","bundled":false,"status":"error","last_error":"/plugins/draft.lua:12: syntax error","failed_path":"/plugins/draft.lua",
			 "calls":8,"errors":2,"timeouts":1,"state_resets":1,"wait_modes":["my ci/build"],"actions":["my ci/report"],"events":["status_changed"],"events_dropped":3,
			 "subscriptions":[{"id":"my ci/observe","event":"note_added","durable":false},{"id":"my ci/save","event":"ticket_created","durable":true}],
			 "active_runtime":{"install_id":"runtime1","name":"ci","version":"1","api_version":2,"source_sha256":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
			 "reload_error":{"message":"/plugins/draft.lua:12: syntax error","scope":"plugin"},
			 "callback_failures":1,"last_registry_queue_delay_ms":1.25,"last_event_queue_delay_ms":0},
			{"name":"slack","bundled":true,"status":"loaded","calls":0,"errors":0,"timeouts":0,"state_resets":0,"channel_types":["slack/post"],"events_dropped":0,
			 "active_runtime":{"install_id":"runtime2","name":"slack","version":"1","source_sha256":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},"callback_failures":0},
			{"name":"new","path":"/plugins/new.lua","bundled":false,"status":"error","last_error":"missing file","calls":0,"errors":0,"timeouts":0,"state_resets":0,"events_dropped":0,
			 "reload_error":{"message":"missing file","scope":"plugin"},"callback_failures":0}]`},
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
