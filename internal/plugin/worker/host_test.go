package worker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
)

func TestWorkerHTTPAcceptedWithPartialBody(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Length", "100")
		w.Header().Set("X-Receipt", "accepted")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("partial"))
	}))
	defer srv.Close()
	pkg := source(fmt.Sprintf(`return k.plugin{name='ci',api_version=2,permissions={'http:%s'},
 commands={{id='post',label='Post',scope='board',run=function()
   local r = k.http.request{method='POST',url='%s'}
   return {status=r.status,receipt=r.headers['X-Receipt'],body=r.body,body_error=r.body_error}
 end}}}`, srv.URL, srv.URL))
	p, _, err := Load(t.Context(), pkg, lua.Options{}, []string{"http:" + srv.URL})
	require.NoError(t, err)
	defer p.Close(t.Context())
	result, err := p.Invoke(t.Context(), "command", "post", json.RawMessage(`{}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"status":202,"receipt":"accepted","body":"partial","body_error":"read failed"}`, string(result))
	require.Equal(t, int32(1), requests.Load())
}

func TestHostPermissionIntersection(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, "/never", http.StatusFound)
	}))
	defer srv.Close()
	pkg := source(fmt.Sprintf(`
local function fetch()
  local token=k.credentials.get('TOKEN')
  local res=k.http.request{url='%s',headers={Authorization=token}}
  k.state.set('status',res.status)
  return {status=k.state.get('status')}
end
return k.plugin{name='ci',api_version=2,
 permissions={'credential:TOKEN','http:%s','state.read','state.write'},
 commands={{id='fetch',label='Fetch',scope='board',run=fetch}},
 views={{id='badge',kind='card_badge',label='Badge',render=fetch}}}`, srv.URL, srv.URL))
	for _, tc := range []struct {
		name, kind, id string
		grants         []string
		wantRequests   int32
	}{
		{"wrong origin", "command", "fetch", []string{"credential:TOKEN", "http:https://example.org"}, 0},
		{"missing credential", "command", "fetch", []string{"http:" + srv.URL}, 0},
		{"view", "view", "badge", []string{"credential:TOKEN", "http:" + srv.URL, "state.read", "state.write"}, 0},
		{"granted", "command", "fetch", []string{"credential:TOKEN", "http:" + srv.URL, "state.read", "state.write"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests.Store(0)
			p, _, err := Load(t.Context(), pkg, lua.Options{StateDir: t.TempDir(), LookupEnv: func(string) string { return "fixture" }}, tc.grants)
			require.NoError(t, err)
			defer p.Close(t.Context())
			result, err := p.Invoke(t.Context(), tc.kind, tc.id, json.RawMessage(`{}`))
			if tc.wantRequests == 0 {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.JSONEq(t, `{"status":302}`, string(result))
			}
			require.Equal(t, tc.wantRequests, requests.Load())
		})
	}
}
