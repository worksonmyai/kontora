package remote

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/web"
)

func TestClientLogsRunRequiresConfirmedOccurrence(t *testing.T) {
	const stage = "build & test"
	for _, tc := range []struct {
		name, body, wantError string
		status                int
	}{
		{name: "first capture", body: `{"content":"first occurrence\n","stage":"build & test","run":0}`},
		{name: "older daemon", body: `{"content":"latest log"}`, wantError: "did not confirm the requested log occurrence"},
		{name: "missing occurrence", body: `{"content":"latest log","stage":"build & test"}`, wantError: "did not confirm the requested log occurrence"},
		{name: "missing stage", body: `{"content":"latest log","run":0}`, wantError: "did not confirm the requested log occurrence"},
		{name: "mismatched occurrence", body: `{"content":"later log","stage":"build & test","run":1}`, wantError: `returned stage "build & test" run 1`},
		{name: "mismatched stage", body: `{"content":"different log","stage":"review","run":0}`, wantError: `returned stage "review" run 0`},
		{name: "missing content", body: `{"stage":"build & test","run":0}`, wantError: web.ErrLogNotFound.Error()},
		{name: "unretained run", body: `{"error":"log not found"}`, status: http.StatusNotFound, wantError: web.ErrLogNotFound.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/tickets/tst-log/logs", r.URL.Path)
				assert.Equal(t, "run=0&stage=build+%26+test", r.URL.RawQuery)
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)

			content, err := New(srv.URL, "").LogsRun("tst-log", stage, 0)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				assert.Empty(t, content)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "first occurrence\n", content)
		})
	}
}
