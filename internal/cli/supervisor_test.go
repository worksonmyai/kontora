package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSupervisorTool(t *testing.T) {
	body := filepath.Join(t.TempDir(), "body.md")
	require.NoError(t, os.WriteFile(body, []byte("Combined change."), 0o600))
	cases := []struct {
		name    string
		args    []string
		noEnv   bool
		status  int
		want    map[string]any
		wantErr string
	}{
		{name: "inspect", args: []string{"inspect"}, want: map[string]any{"name": "inspect", "request_id": "", "arguments": map[string]any{}}},
		{name: "flags after the child", args: []string{"retry", "kon-c1", "--request-id", "r1"},
			want: map[string]any{"name": "retry", "request_id": "r1", "arguments": map[string]any{"child": "kon-c1"}}},
		{name: "create with deps and body", args: []string{"create", "--request-id", "c1", "--title", "Add API", "--body-file", body, "--dep", "kon-a", "--dep", "kon-b"},
			want: map[string]any{"name": "create", "request_id": "c1", "arguments": map[string]any{"title": "Add API", "body": "Combined change.", "base": "", "deps": []any{"kon-a", "kon-b"}}}},
		{name: "set-base", args: []string{"set-base", "kon-c1", "release", "--request-id", "b1"},
			want: map[string]any{"name": "set-base", "request_id": "b1", "arguments": map[string]any{"child": "kon-c1", "base": "release"}}},
		{name: "write without request ID", args: []string{"start", "kon-c1"}, wantErr: "--request-id is required"},
		{name: "missing child", args: []string{"start", "--request-id", "s1"}, wantErr: "usage: kontora supervisor start CHILD"},
		{name: "unknown command", args: []string{"merge", "--request-id", "m1"}, wantErr: `unknown supervisor command "merge"`},
		{name: "outside a turn", args: []string{"inspect"}, noEnv: true, wantErr: "not a supervisor turn"},
		{name: "refusal", args: []string{"start", "kon-x", "--request-id", "s2"}, status: http.StatusForbidden, wantErr: "refused: not a child"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/supervisor-tool", r.URL.Path)
				assert.Equal(t, "Bearer ksup_test", r.Header.Get("Authorization"))
				require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
				if tc.status != 0 {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(`{"error":"not a child"}`))
					return
				}
				_, _ = w.Write([]byte(`{"result":"ok"}`))
			}))
			defer srv.Close()
			env := map[string]string{SupervisorURLEnv: srv.URL, SupervisorTokenEnv: "ksup_test"}
			if tc.noEnv {
				env = nil
			}
			var out bytes.Buffer
			err := SupervisorTool(tc.args, &out, func(k string) string { return env[k] })
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.Contains(t, out.String(), `"result": "ok"`)
		})
	}
}
